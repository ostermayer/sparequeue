package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/tray"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestClipboardOnlyOnRequest(t *testing.T) {
	d := desktopHome(t)
	t.Setenv("PATH", d)
	t.Setenv("WAYLAND_DISPLAY", "test")
	dir, err := os.MkdirTemp("", "c")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := config.Paths{Run: dir, State: dir}
	c := iconController{paths: p, cfg: &config.Config{Worker: &config.Worker{Name: "worker-1"}}}
	if c.prepareJoin(t.Context()) == nil || c.notice != noClipboard {
		t.Fatal("no clipboard guidance")
	}
	script := func(name, body string) {
		if err := os.WriteFile(filepath.Join(d, name), []byte("#!/bin/sh\n"+body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script("wl-paste", `echo read >> "$HOME/reads"; /bin/cat "$HOME/clip"`)
	script("wl-copy", `/bin/cat > "$HOME/clip"`)
	ln, err := transport.Listen(worker.ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var joins atomic.Int32
	var stopped atomic.Bool
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stop" {
			stopped.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path == "/join" {
			joins.Add(1)
			json.NewEncoder(w).Encode(pool.JoinResult{Joined: &pool.Joined{HubAddress: "127.0.0.1:7429"}})
			return
		}
		json.NewEncoder(w).Encode(worker.Status{Phase: "inactive"})
	}))
	s, err := pool.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := s.CreateInvite("", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	clip := clipboardTools()
	if err := clip.copy(ctx, token); err != nil {
		t.Fatal(err)
	}
	c.view(ctx, true)
	if _, err := os.Stat(filepath.Join(d, "reads")); !os.IsNotExist(err) {
		t.Fatal("read before click")
	}
	for i := range 2 {
		if err := c.prepareJoin(ctx); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(c.confirm, "127.0.0.1:7429") || strings.Contains(c.confirm, token) || c.view(ctx, true).Fingerprint == "" || joins.Load() != int32(i) {
			t.Fatal("confirmation")
		}
		if c.perform(ctx, tray.Item{Action: "confirm", Value: "stale"}) == nil {
			t.Fatal("stale confirmation")
		}
		want := ""
		if i == 1 {
			want = "other text"
			if err := clip.copy(ctx, want); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.perform(ctx, tray.Item{Action: "confirm", Value: c.key}); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(d, "clip"))
		if err != nil || string(b) != want || c.pending.Value != "" || !c.firstOffer || c.fingerprint != "" {
			t.Fatal("conditional clear", err)
		}
		if err := clip.copy(ctx, token); err != nil {
			t.Fatal(err)
		}
	}
	if joins.Load() != 2 {
		t.Fatal(joins.Load())
	}
	t.Setenv("WAYLAND_DISPLAY", "")
	script("zenity", `/bin/cat "$HOME/clip"`)
	if err := c.perform(ctx, tray.Item{Action: "join"}); err != nil {
		t.Fatal("dialog fallback", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c.view(ctx, false)
		if c.pending.Value == token {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if c.pending.Value != token || len(c.clip.read) != 0 {
		t.Fatal("dialog fallback", c.pending.Value)
	}
	if err := c.perform(ctx, tray.Item{Action: "cancel"}); err != nil || c.pending.Value != "" {
		t.Fatal("cancel join", err)
	}
	if !c.click(ctx, tray.Item{Action: "quit"}) || !stopped.Load() {
		t.Fatal("quit left worker running")
	}
}

func TestTrayPublicWarningAndAllAddresses(t *testing.T) {
	d := desktopHome(t)
	t.Setenv("PATH", d)
	t.Setenv("WAYLAND_DISPLAY", "test")
	sec, _, _ := pool.NewSecret()
	tok, err := pool.EncodeInvite(pool.Invite{
		Address:     "198.51.100.10:7429",
		Alternates:  []string{"10.0.0.5:7429"},
		Fingerprint: strings.Repeat("c", 64),
		Secret:      sec,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "wl-paste"), []byte("#!/bin/sh\nprintf '%s' '"+tok+"'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "wl-copy"), []byte("#!/bin/sh\ncat >/dev/null\n"), 0700); err != nil {
		t.Fatal(err)
	}
	c := iconController{paths: config.Paths{Run: d, State: d}, cfg: &config.Config{Worker: &config.Worker{Name: "w1"}}}
	if err := c.prepareJoin(t.Context()); err != nil {
		t.Fatal(err)
	}
	v := c.view(t.Context(), true)
	if !strings.Contains(v.Confirm, "198.51.100.10:7429, 10.0.0.5:7429") || !strings.Contains(v.PublicWarning, "198.51.100.10:7429") || !c.joinPublic {
		t.Fatalf("missing all addresses or public warning: confirm=%q warn=%q pub=%t", v.Confirm, v.PublicWarning, c.joinPublic)
	}
}
