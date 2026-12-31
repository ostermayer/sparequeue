package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
)

func testCycle(t *testing.T, p *proxy) *cycle {
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	c := &cycle{ctx: ctx, cancel: cancel, demand: make(chan chan *model), released: make(chan struct{}, 1)}
	p.cycle.Store(c)
	p.set(llm.Available, "")
	return c
}

func TestFinishedAndCancelledLoad(t *testing.T) {
	p := newProxy("local", 1)
	c := testCycle(t, p)
	r := httptest.NewRequest("POST", "/finished", nil)
	r.Header.Set("Sparequeue-Job", "missing")
	p.ServeHTTP(httptest.NewRecorder(), r)
	if len(c.released) != 0 {
		t.Error("idle timer reset without a job")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r = httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", nil)
	r.Header.Set("Sparequeue-Job", "cancelled")
	p.ServeHTTP(httptest.NewRecorder(), r)
	if len(p.running()) != 0 {
		t.Error("job registered before model load")
	}
}

type heldReply struct {
	*httptest.ResponseRecorder
	deadline        atomic.Bool
	writing, resume chan struct{}
}

func (w *heldReply) SetWriteDeadline(at time.Time) error {
	w.deadline.Store(at.After(time.Now()))
	return nil
}
func (w *heldReply) Write(b []byte) (int, error) {
	if len(b) > 0 {
		close(w.writing)
		<-w.resume
	}
	return len(b), nil
}

type localReply struct{}

func (localReply) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("ok"))}, nil
}

func TestNewCycleAfterBusySlot(t *testing.T) {
	p := newProxy("local", 1)
	var reads atomic.Int32
	p.before = func() { reads.Add(1) }
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	p.chat(httptest.NewRecorder(), r)
	if reads.Load() != 0 {
		t.Error("read power when unavailable")
	}
	reads.Store(0)
	c := testCycle(t, p)
	held := &heldReply{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}), resume: make(chan struct{})}
	done := make(chan struct{})
	go func() { defer close(done); p.chat(held, r) }()
	defer func() { close(held.resume); <-done }()
	(<-c.demand) <- &model{client: &http.Client{Transport: localReply{}}}
	<-held.writing
	if !held.deadline.Load() {
		t.Error("no write deadline")
	}
	p.chat(httptest.NewRecorder(), httptest.NewRequest("POST", "/v1/chat/completions", nil))
	if reads.Load() != 1 {
		t.Error("read power when busy")
	}
	c.cancel()
	testCycle(t, p)
	if p.state() != llm.Available {
		t.Error("slot not released on new cycle")
	}
}
