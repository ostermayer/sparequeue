package main

import (
	"bytes"
	"context"
	"errors"
	"net"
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
)

func TestWaitForApprovalStopsOnErrorsAndOtherWaiter(t *testing.T) {
	// Another waiter already promoted pending.json -> joined.json; waitForApproval returns success.
	dir, err := os.MkdirTemp("", "sq-wait-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	runDir := filepath.Join(dir, "r")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{State: filepath.Join(dir, "s"), Run: runDir}
	store, err := pool.Open(paths.State)
	if err != nil {
		t.Fatal(err)
	}
	want := pool.Joined{HubAddress: "127.0.0.1:7429", HubFingerprint: strings.Repeat("a", 64), WorkerName: "w1"}
	if err := store.SaveJoined(want); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var out bytes.Buffer
	got, err := waitForApproval(ctx, paths, &out)
	if err != nil || got.WorkerName != "w1" {
		t.Fatalf("waitForApproval after other waiter promoted: got=%+v err=%v", got, err)
	}

	// Pending disappeared with no joined.json (cancelled elsewhere) -> returns error immediately, no hang.
	paths2 := config.Paths{State: filepath.Join(t.TempDir(), "s"), Run: runDir}
	_, err = waitForApproval(ctx, paths2, &out)
	if err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForApproval with no pending and no joined: err=%v (must fail without hanging)", err)
	}
}

func TestRemoveWorkerAlwaysNotifiesRunningHub(t *testing.T) {
	dir, err := os.MkdirTemp("", "sq-rm-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	runDir := filepath.Join(dir, "r")
	stateDir := filepath.Join(dir, "s")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	var notified atomic.Bool
	ln, err := transport.Listen(filepath.Join(runDir, "hub.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		_ = transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == "POST" && r.URL.Path == "/pool/remove" && r.URL.Query().Get("name") == "ghost-worker" {
				notified.Store(true)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.NotFound(w, r)
		}))
	}()
	paths := config.Paths{State: stateDir, Run: runDir}
	// ghost-worker is NOT in hub.json (simulating crash between hub.json write and hub notify).
	var out bytes.Buffer
	_ = (command{sub: "remove", name: "ghost-worker"}).runPoolHub(t.Context(), paths, nil, &out)
	if !notified.Load() {
		t.Fatal("sq workers remove did not notify running hub when worker was absent from hub.json")
	}
}

func TestTrayPollsPendingApproval(t *testing.T) {
	// Worker tray polls pending approval (including on fresh controller after restart).
	base := t.TempDir()
	hubState := filepath.Join(base, "hub")
	wrkState := filepath.Join(base, "wrk")
	runDir := filepath.Join(base, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := pool.Open(hubState)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := store.SetListen(ln.Addr().String(), false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	srv := &pool.Server{Store: store, Socket: func(string) string { return "" }}
	go func() { _ = srv.Serve(t.Context(), ln) }()
	tok, _, _, err := store.CreateInvite("tray-w", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	res, err := pool.StartJoin(t.Context(), wrkState, tok, "tray-w")
	if err != nil || res.Pending == nil {
		t.Fatalf("StartJoin: %+v err=%v", res, err)
	}
	if _, _, err := store.AcceptPending("tray-w", res.Pending.Code, nil, now); err != nil {
		t.Fatal(err)
	}
	// Fresh iconController (simulates tray restart with no in-memory join state).
	ctrl := &iconController{
		paths: config.Paths{State: wrkState, Run: runDir, Config: filepath.Join(base, "config.json")},
		cfg:   &config.Config{Worker: &config.Worker{Name: "tray-w", PoolOnly: true}},
	}
	v := ctrl.view(t.Context(), true)
	if v.Local == nil || v.Local.Joined == nil || v.Local.Joined.WorkerName != "tray-w" || !v.FirstOffer {
		t.Fatalf("tray did not poll and complete pending approval: local=%+v firstOffer=%t", v.Local, v.FirstOffer)
	}
}
