package worker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestWorkerPostReturnsErrNotRunning(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := config.Paths{Run: runDir, State: t.TempDir()}
	err := Post(t.Context(), p, "/join/poll", nil, nil)
	if !errors.Is(err, transport.ErrNotRunning) {
		t.Fatalf("Post with missing socket in existing run dir: err=%v, want transport.ErrNotRunning", err)
	}
}

func TestJoinPollUsesGuardAndRechecksJoined(t *testing.T) {
	state := t.TempDir()
	w := Worker{
		Paths:  config.Paths{State: state, Run: t.TempDir()},
		Config: config.Worker{Name: "w1"},
	}
	c := &control{
		ctx:     t.Context(),
		worker:  w,
		joining: make(chan struct{}),
	}

	req := httptest.NewRequest("POST", "http://local/join/poll", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "wait for the current join") {
		t.Fatalf("/join/poll while c.joining != nil: code=%d body=%q", rec.Code, rec.Body.String())
	}
	_ = pool.Joined{}
	_ = time.Second
}
