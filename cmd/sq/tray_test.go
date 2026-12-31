package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/tray"
)

func TestTrayEntryAndLogin(t *testing.T) {
	d := desktopHome(t)
	if _, err := parse([]string{"tray"}); err != nil {
		t.Error(err)
	}
	exe := "/opt/sparequeue/bin/sq"
	if err := launcher(exe, true, io.Discard); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(d, "applications/sparequeue.desktop"))
	if err != nil || !bytes.Contains(b, []byte("Exec="+desktopPath(exe)+" tray\n")) {
		t.Error("launcher does not start tray")
	}
	for _, systemd := range []bool{false, true} {
		if err := linuxLogin(d, "worker", exe, true, systemd, io.Discard); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(d, "autostart/sparequeue-tray.desktop")
		b, err = os.ReadFile(path)
		if err != nil || !strings.Contains(string(b), desktopPath(exe)+" tray") {
			t.Error("no login icon", err)
		}
		if err := linuxLogin(d, "worker", exe, false, systemd, io.Discard); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Error("left tray file")
		}
	}
}

func TestTrayHubControls(t *testing.T) {
	d := desktopHome(t)
	t.Setenv("PATH", d)
	t.Setenv("WAYLAND_DISPLAY", "")
	if err := os.WriteFile(filepath.Join(d, "xclip"), []byte("#!/bin/sh\n/bin/cat > \"$HOME/clip\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "h")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := config.Paths{Run: dir, State: dir}
	c := iconController{paths: p, cfg: &config.Config{Hub: &config.Hub{}}}
	store, err := pool.Open(p.State)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	ln, err := transport.Listen(hub.ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var reloaded, removed atomic.Bool
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.RequestURI() {
		case "/status", "/network":
			io.WriteString(w, "[]")
			return
		case "/pool/reload":
			reloaded.Store(true)
		case "/pool/remove?name=worker-1":
			removed.Store(true)
		default:
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := c.perform(ctx, tray.Item{Action: "invite"}); err != nil || !reloaded.Load() {
		t.Fatal("invite", err)
	}
	b, err := os.ReadFile(filepath.Join(d, "clip"))
	if err != nil {
		t.Fatal(err)
	}
	inv, err := pool.ParseInvite(string(b))
	if err != nil || inv.Address != "127.0.0.1:7429" {
		t.Fatal("copied invite", err)
	}
	key, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	burned, err := store.BurnInvite(inv.Secret, "worker-1", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPending(burned, "worker-1", "127.0.0.1", key, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AcceptPending("worker-1", "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"cancel", "confirm"} {
		if err := c.perform(ctx, tray.Item{Action: "remove", Value: "worker-1"}); err != nil {
			t.Fatal(err)
		}
		v := c.view(ctx, true)
		if len(v.Workers) != 1 || v.Workers[0] != "worker-1" || !strings.Contains(v.Confirm, "worker-1") || removed.Load() {
			t.Fatal("missing confirmation", v)
		}
		if err := c.perform(ctx, tray.Item{Action: action, Value: v.ConfirmKey}); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.view(ctx, true).Workers) != 0 || !removed.Load() {
		t.Fatal("worker still enrolled")
	}
}
