package worker

import (
	"context"
	"errors"
	"net/http"
	"os"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestClientRequiresPrivateRuntime(t *testing.T) {
	d, err := os.MkdirTemp("", "client")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(d)
	p := config.Paths{Run: d}
	ln, err := transport.Listen(ControlSocket(p))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte("{}"))
	}))
	if err = os.Chmod(d, 0750); err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if err == nil || errors.Is(err, transport.ErrNotRunning) {
			t.Errorf("expected permission error, got %v", err)
		}
	}
	_, err = AskStatus(ctx, p)
	check(err)
	_, err = Observe(ctx, p)
	check(err)
	check(Post(ctx, p, "/power", map[string]int{"ask_seconds": 30}, nil))
	if calls.Load() != 0 {
		t.Fatal("called before checking folder permissions")
	}
}
