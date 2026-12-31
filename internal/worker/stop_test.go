package worker

import (
	"context"
	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/transport"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStopHasDeadline(t *testing.T) {
	dir, err := os.MkdirTemp("", "d")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	p := config.Paths{Run: dir}
	lock, err := files.Lock(filepath.Join(dir, "worker.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	l, err := transport.Listen(ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go transport.Serve(t.Context(), l, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	done := make(chan error, 1)
	go func() { done <- AskStop(t.Context(), p) }()
	select {
	case err := <-done:
		if err != context.DeadlineExceeded {
			t.Error(err)
		}
	case <-time.After(25 * time.Second):
		t.Error("missing stop deadline")
	}
}
func TestControlDuringScan(t *testing.T) {
	w, _ := testWorker(t)
	if err := os.Truncate(w.Config.Model, 1<<32); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	end := make(chan error, 1)
	go func() { end <- w.Start(ctx) }()
	defer func() { cancel(); <-end }()
	until := time.Now().Add(10 * time.Second)
	for {
		if _, err := AskStatus(ctx, w.Paths); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("no status while scanning")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	if err := AskStop(c, w.Paths); err != nil {
		t.Fatal(err)
	}
}

// Start the replacement before joining the original goroutine.
func TestImmediateRestartKeepsBothSockets(t *testing.T) {
	w, _ := testWorker(t)
	w.Config.MainsPowerOnly = true
	w.ReadPower = func(context.Context, bool) Supply { return battery }
	end := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	run := func() {
		go func() { end <- w.Start(ctx) }()
		waitFor(t, func() bool { s, err := AskStatus(ctx, w.Paths); return err == nil && s.Hub })
	}
	run()
	for range 12 {
		if err := AskStop(ctx, w.Paths); err != nil {
			t.Fatal(err)
		}
		for _, socket := range []string{ControlSocket(w.Paths), HubSocket(w.Paths, w.Config.Name)} {
			if _, err := os.Lstat(socket); !os.IsNotExist(err) {
				t.Fatalf("socket outlived lock: %s", socket)
			}
		}
		run()
		if err := <-end; err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := <-end; err != nil {
		t.Fatal(err)
	}
}
