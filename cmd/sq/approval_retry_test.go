package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
)

func TestApprovalPollRetriesTransientHubRestartCLIAndTray(t *testing.T) {
	// Start a real hub, create pending join, then stop the hub to simulate restart.
	base, err := os.MkdirTemp("", "sq-poll-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	hubState := filepath.Join(base, "h")
	wrkState := filepath.Join(base, "w")
	runDir := filepath.Join(base, "r")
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
	addr := ln.Addr().String()
	if err := store.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	srvCtx, srvCancel := context.WithCancel(t.Context())
	srv := &pool.Server{Store: store, Socket: func(string) string { return "" }}
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		_ = srv.Serve(srvCtx, ln)
	}()
	tok, _, _, err := store.CreateInvite("w1", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	res, err := pool.StartJoin(t.Context(), wrkState, tok, "w1")
	if err != nil || res.Pending == nil {
		t.Fatalf("StartJoin: %+v err=%v", res, err)
	}
	// Stop hub so every poll fails transiently (connection refused).
	srvCancel()
	<-srvDone

	paths := config.Paths{State: wrkState, Run: runDir, Config: filepath.Join(base, "config.json")}
	var out bytes.Buffer
	failures := 0
	for i := 1; i <= 6; i++ {
		done, _, perr := approvalPollStep(t.Context(), paths, res.Pending.HubFingerprint, &out, &failures)
		if done || perr != nil {
			t.Fatalf("poll %d ended prematurely on unreachable hub: done=%t err=%v", i, done, perr)
		}
	}
	if got := strings.Count(out.String(), "Can't reach the hub. Trying again."); got != 1 {
		t.Fatalf("CLI notice count after 6 failures = %d, want 1; out=%q", got, out.String())
	}

	// Tray: 6 transient failures should set notice once after 3rd and never drop Pending.
	ctrl := &iconController{
		paths: paths,
		cfg:   &config.Config{Worker: &config.Worker{Name: "w1", PoolOnly: true}},
	}
	for i := 1; i <= 6; i++ {
		ctrl.lastPoll = time.Time{}
		v := ctrl.view(t.Context(), false)
		if v.Local == nil || v.Local.Pending == nil {
			t.Fatalf("tray dropped pending on transient failure %d", i)
		}
		if i < 3 && v.Notice != "" {
			t.Fatalf("tray set notice too early at failure %d: %q", i, v.Notice)
		}
		if i == 3 && v.Notice != "Can't reach the hub. Trying again." {
			t.Fatalf("tray notice at failure 3 = %q", v.Notice)
		}
	}

	// Restart hub on the same address: good answer ("pending") resets failure counter.
	ln2, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("could not rebind %s: %v", addr, err)
	}
	srvCtx2, srvCancel2 := context.WithCancel(t.Context())
	defer srvCancel2()
	go func() { _ = srv.Serve(srvCtx2, ln2) }()

	done, _, perr := approvalPollStep(t.Context(), paths, res.Pending.HubFingerprint, &out, &failures)
	if done || perr != nil || failures != 0 {
		t.Fatalf("after hub restart: done=%t err=%v failures=%d", done, perr, failures)
	}
	// Stop hub again: 3 more failures prints the notice a second time.
	srvCancel2()
	ln2.Close()
	for i := 1; i <= 3; i++ {
		done, _, perr = approvalPollStep(t.Context(), paths, res.Pending.HubFingerprint, &out, &failures)
		if done || perr != nil {
			t.Fatalf("second outage poll %d ended prematurely: done=%t err=%v", i, done, perr)
		}
	}
	if got := strings.Count(out.String(), "Can't reach the hub. Trying again."); got != 2 {
		t.Fatalf("CLI notice count after second outage = %d, want 2; out=%q", got, out.String())
	}

	// Unrecoverable error (missing pending-key.pem) ends waiting immediately.
	if err := os.Remove(filepath.Join(wrkState, "pool", "pending-key.pem")); err != nil {
		t.Fatal(err)
	}
	done, _, perr = approvalPollStep(t.Context(), paths, res.Pending.HubFingerprint, &out, &failures)
	if !done || perr == nil || !errors.Is(perr, os.ErrNotExist) {
		t.Fatalf("missing key should end wait immediately: done=%t err=%v", done, perr)
	}
}
