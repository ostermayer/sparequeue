package hub

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func TestWorkerLostMovesImmediatelyAndLimitSurvivesHubRestart(t *testing.T) {
	// Part 1: w1 drops connection mid-answer -> worker_lost -> w2 finishes with plain diagnosis.
	h := testHub(t, "drop")
	h.Rest = 10 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}, {Name: "w2", Slots: 1}}
	var w1Hit atomic.Bool
	var stopW1 func()
	stopW1 = connectCustom(t, h, "w1", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			w1Hit.Store(true)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"half\"}}]}\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			stopW1()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h)
	waitFor(t, "w1 claimed and dropped", func() bool { return w1Hit.Load() })
	connectCustom(t, h, "w2", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-b","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			(&fake.Server{Script: fake.Steps(read, finish)}).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	waitFor(t, "drop completes on w2", func() bool { return get(t, h, "drop").Phase == queue.Done })
	if tr := get(t, h, "drop").Tries; len(tr) != 1 || tr[0].Code != llm.ReasonWorkerLost {
		t.Fatalf("expected worker_lost try, got %+v", tr)
	}

	// Part 2: Limit of 3 across a hub restart in the middle.
	h2 := testHub(t, "across-restart")
	h2.Rest = 10 * time.Millisecond
	h2.Config.Limits.Attempts = 3
	h2.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}}
	var fails atomic.Int32
	connectCustom(t, h2, "w1", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			fails.Add(1)
			http.Error(w, "err", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	ctx1, cancel1 := context.WithCancel(t.Context())
	done1 := make(chan error, 1)
	go func() { done1 <- h2.Run(ctx1) }()
	waitFor(t, "2 tries before restart", func() bool { return len(get(t, h2, "across-restart").Tries) >= 2 })
	cancel1()
	<-done1

	// Restart hub on same store: remaining retries finish and fail at 4 total tries (not reset!).
	run(t, h2)
	waitFor(t, "failed after restart at limit 3", func() bool {
		return get(t, h2, "across-restart").Phase == queue.Failed
	})
	if n := len(get(t, h2, "across-restart").Tries); n != 4 {
		t.Fatalf("limit did not persist across restart: got %d tries, want 4", n)
	}
}

func TestOneNotificationForTenFailuresAndNoLeak(t *testing.T) {
	h := testHub(t)
	h.Rest = 5 * time.Millisecond
	h.Config.Limits.Attempts = 1
	h.Config.Workers = []config.Machine{{Name: "secret-worker", Slots: 2}}

	var mu sync.Mutex
	var notes []string
	h.Notify = func(_ context.Context, msg string) {
		mu.Lock()
		notes = append(notes, msg)
		mu.Unlock()
	}
	startContextFailures(t, h)
	mu.Lock()
	got := append([]string(nil), notes...)
	mu.Unlock()
	if len(got) != 1 || got[0] != NotifyJobFailed {
		t.Fatalf("expected exactly 1 fixed notification %q for 10 failures, got %v", NotifyJobFailed, got)
	}
	for _, bad := range []string{"secret-job", "secret-worker", "secret-model", "secret-brief"} {
		if strings.Contains(got[0], bad) {
			t.Fatalf("notification leaked %q: %q", bad, got[0])
		}
	}
}

func startContextFailures(t *testing.T, h *Hub) {
	t.Helper()
	for i := range 10 {
		name := fmt.Sprintf("secret-job-%02d", i)
		if err := h.Store.Add(t.Context(), queue.New{Name: name, Kind: taskKind, Brief: []byte("secret-brief")}); err != nil {
			t.Fatal(err)
		}
	}
	connectCustom(t, h, "secret-worker", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"secret-model","state":"available","context":128}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			http.Error(w, `{"error":{"type":"exceed_context_size_error"}}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h)
	waitFor(t, "all 10 jobs failed", func() bool {
		jobs, _ := h.Store.List()
		return len(jobs) == 10 && !slices.ContainsFunc(jobs, func(j queue.Job) bool { return j.Phase != queue.Failed })
	})
}
