package worker

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/sandbox"
)

// Hold the server before bind. A check after the health response would
// never stop this load in time.
func TestMainsCheckDuringLoad(t *testing.T) {
	w, _ := testWorker(t, "--fake-load=5m")
	w.Config.MainsPowerOnly = true
	var unplugged atomic.Bool
	w.ReadPower = func(context.Context, bool) Supply {
		if unplugged.Load() {
			return Supply{HasBattery: true, OnBattery: true, Percent: -1}
		}
		return Supply{HasBattery: true, Percent: 81}
	}
	ctx, cancel := context.WithCancel(t.Context())
	end := make(chan error, 1)
	go func() { end <- w.Start(ctx) }()
	defer func() {
		cancel()
		if err := <-end; err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, func() bool {
		status, err := AskStatus(ctx, w.Paths)
		_, keyErr := os.Stat(filepath.Join(w.Paths.Run, "model-key"))
		return err == nil && status.Detail == "Loading model" && keyErr == nil
	})
	unplugged.Store(true)
	waitFor(t, func() bool {
		status, err := AskStatus(ctx, w.Paths)
		return err == nil && status.Power.OnBattery && status.Phase == "paused"
	})
	if _, err := os.Stat(filepath.Join(w.Paths.Run, "model-key")); !os.IsNotExist(err) {
		t.Error("loading process did not clean up")
	}
}

func TestStorageGuardDoesNotNeedAHealthResponse(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	m := model{spec: sandbox.Spec{Scratch: dir, Socket: filepath.Join(dir, "socket")}, cancel: cancel, guardDone: make(chan struct{})}
	go m.guard(ctx)
	file := filepath.Join(dir, "sparse")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(file, sandbox.MaxWritten+1); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.guardDone:
		if ctx.Err() == nil || m.limit == nil {
			t.Fatal("limit did not stop launch")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("storage guard did not run")
	}
}
