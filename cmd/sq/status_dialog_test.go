package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestPromptUsedInviteAlertChecksInviteID(t *testing.T) {
	dir := t.TempDir()
	store, err := pool.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tok1, _, _, err := store.CreateInvite("", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv1, err := pool.ParseInvite(tok1)
	if err != nil {
		t.Fatal(err)
	}
	// Create a legitimate pending worker named "w1" belonging to inv1.
	key, err := pool.LoadOrCreateKey(dir+"/k.pem", "w1", false)
	if err != nil {
		t.Fatal(err)
	}
	s1, err := store.BurnInvite(inv1.Secret, "w1", "10.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPending(s1, "w1", "10.0.0.1", key.Public, "654321", nil, now); err != nil {
		t.Fatal(err)
	}

	// Alert from a DIFFERENT invite (inv2) that happens to carry Name="w1" must NOT ask to refuse inv1's w1!
	var out bytes.Buffer
	q := dialog(strings.NewReader("y\n"), &out)
	alert := pool.UsedInviteAlert{InviteID: "other-invite-id", Name: "w1", Address: "10.0.0.2"}
	if err := promptUsedInviteAlert(t.Context(), config.Paths{State: dir, Run: dir}, store, q, alert, &out); err != nil {
		t.Fatalf("promptUsedInviteAlert: %v", err)
	}
	if strings.Contains(out.String(), "Refuse w1") {
		t.Fatalf("promptUsedInviteAlert offered to refuse unrelated pending worker: %q", out.String())
	}
	pending, err := store.Pending(now)
	if err != nil || len(pending) != 1 || pending[0].ID != s1.ID {
		t.Fatalf("unrelated pending worker was modified: %+v err=%v", pending, err)
	}
}

func TestStatusHintInProblemState(t *testing.T) {
	base, err := os.MkdirTemp("", "sq-status-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	runDir := filepath.Join(base, "r")
	stateDir := filepath.Join(base, "s")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var currentStatus worker.Status
	ln, err := transport.Listen(worker.ControlSocket(config.Paths{Run: runDir}))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		_ = transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				_ = json.NewEncoder(w).Encode(currentStatus)
				return
			}
			http.NotFound(w, r)
		}))
	}()

	paths := config.Paths{State: stateDir, Run: runDir}
	cfg := &config.Config{Worker: &config.Worker{Name: "w1", Hub: "user@example"}}

	// Case 1: non-pool SSH worker offline -> Next: sq start (never sq worker test).
	currentStatus = worker.Status{Name: "w1", Phase: "problem", State: llm.Problem, Hub: false, Detail: "Hub connection lost."}
	var out bytes.Buffer
	if err := computerStatus(t.Context(), paths, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Next: sq start") {
		t.Fatalf("lost SSH hint = %q, want Next: sq start", out.String())
	}

	// Case 2: active worker with hub connected in problem -> must not suggest bare "Next: sq worker test".
	currentStatus = worker.Status{Name: "w1", Phase: "problem", State: llm.Problem, Hub: true, Detail: "sandbox error"}
	out.Reset()
	if err := computerStatus(t.Context(), paths, cfg, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Next: sq worker test\n") {
		t.Fatalf("active worker problem hint suggested bare sq worker test: %q", out.String())
	}
}

func TestDialogDoesNotBlockPollAndTimesOut(t *testing.T) {
	bin := t.TempDir()
	// Fake zenity that sleeps forever to verify the poll loop stays responsive.
	zenity := filepath.Join(bin, "zenity")
	if err := os.WriteFile(zenity, []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/bin:/usr/bin")
	t.Setenv("WAYLAND_DISPLAY", "")

	oldTimeout := joinDialogTimeout
	joinDialogTimeout = 150 * time.Millisecond
	defer func() { joinDialogTimeout = oldTimeout }()

	base, err := os.MkdirTemp("", "sq-dlg-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	ctrl := &iconController{
		paths: config.Paths{State: filepath.Join(base, "s"), Run: filepath.Join(base, "r")},
		cfg:   &config.Config{Worker: &config.Worker{Name: "w1", PoolOnly: true}},
	}
	start := time.Now()
	if err := ctrl.prepareJoin(t.Context()); err != nil {
		t.Fatalf("prepareJoin: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("prepareJoin blocked poll loop for %v while zenity was open", elapsed)
	}
	// After dialog timeout elapses, view() consumes the timeout result cleanly.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		v := ctrl.view(t.Context(), false)
		if v.Notice != "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("zenity dialog did not time out and report notice")
}
