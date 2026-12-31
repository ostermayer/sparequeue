package hub

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestPostHubControlReturnsErrNotRunningWhenHubStopped(t *testing.T) {
	base, err := os.MkdirTemp("", "sq-hubctl-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	runDir := filepath.Join(base, "r")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{State: filepath.Join(base, "s"), Run: runDir}

	// Case 1: runDir exists, hub.sock does not (ENOENT).
	if _, err := AskAcceptWorker(t.Context(), paths, "w1", "123456"); !errors.Is(err, transport.ErrNotRunning) {
		t.Fatalf("AskAcceptWorker (ENOENT) = %v, want transport.ErrNotRunning", err)
	}
	if err := AskRefuseWorker(t.Context(), paths, "w1"); !errors.Is(err, transport.ErrNotRunning) {
		t.Fatalf("AskRefuseWorker (ENOENT) = %v, want transport.ErrNotRunning", err)
	}

	// Case 2: stale hub.sock exists with no listener (ECONNREFUSED).
	ln, err := net.Listen("unix", ControlSocket(paths))
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	if _, err := AskAcceptWorker(t.Context(), paths, "w1", "123456"); !errors.Is(err, transport.ErrNotRunning) {
		t.Fatalf("AskAcceptWorker (ECONNREFUSED) = %v, want transport.ErrNotRunning", err)
	}
	if err := AskRefuseWorker(t.Context(), paths, "w1"); !errors.Is(err, transport.ErrNotRunning) {
		t.Fatalf("AskRefuseWorker (ECONNREFUSED) = %v, want transport.ErrNotRunning", err)
	}
}
