package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func connectCustom(t *testing.T, h *Hub, name string, handler http.HandlerFunc) func() {
	t.Helper()
	ln, err := transport.Listen(worker.HubSocket(h.Paths, name))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go transport.Serve(ctx, ln, handler)
	return cancel
}

func TestCutOffSameMachineHintThenOtherMachineAndToolCallCutOff(t *testing.T) {
	h := testHub(t, "one")
	h.Rest = 15 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}, {Name: "w2", Slots: 1}}

	var w1Calls, w1SawHint, w2Calls atomic.Int32
	cutText := "data: {\"choices\":[{\"delta\":{\"content\":\"half\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
	cutTool := "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"report_finding\",\"arguments\":\"{\\\"title\\\":\\\"half\"}}]}}]}\ndata: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\ndata: [DONE]\n"

	connectCustom(t, h, "w1", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available","context":8192}`))
		case "/v1/chat/completions":
			var req struct{ Messages []llm.Message }
			_ = json.NewDecoder(r.Body).Decode(&req)
			for _, m := range req.Messages {
				if m.Role == llm.User && strings.Contains(m.Content, "cut off") {
					w1SawHint.Add(1)
				}
			}
			n := w1Calls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if n == 1 {
				_, _ = w.Write([]byte(cutText))
			} else {
				_, _ = w.Write([]byte(cutTool))
			}
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	run(t, h)
	waitFor(t, "w1 retried once with hint", func() bool { return w1Calls.Load() >= 2 })
	connectCustom(t, h, "w2", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"model":"model-b","state":"available","context":8192}`))
		case "/v1/chat/completions":
			w2Calls.Add(1)
			(&fake.Server{Script: fake.Steps(read, finish)}).ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	waitFor(t, "done on w2 after w1 same-machine retry", func() bool {
		return get(t, h, "one").Phase == queue.Done
	})
	if w1Calls.Load() != 2 || w1SawHint.Load() < 1 || w2Calls.Load() < 1 {
		t.Fatalf("expected w1 same-machine retry with hint then w2: w1=%d hint=%d w2=%d", w1Calls.Load(), w1SawHint.Load(), w2Calls.Load())
	}
	job := get(t, h, "one")
	if len(job.Tries) != 2 || job.Tries[0].Code != llm.ReasonCutOff || job.Tries[1].Code != llm.ReasonCutOff {
		t.Fatalf("unexpected tries: %+v", job.Tries)
	}
}

func TestCrashAfterEachStepBoundedByThreeRetries(t *testing.T) {
	h := testHub(t, "one")
	h.Rest = 10 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}}
	h.Config.Limits.Attempts = 3

	// Model does 1 valid read step, then crashes on the next answer, every single claim!
	var stepCount atomic.Int32
	connectCustom(t, h, "w1", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available"}`))
		case "/v1/chat/completions":
			n := stepCount.Add(1)
			if n%2 == 1 {
				(&fake.Server{Script: fake.Steps(read)}).ServeHTTP(w, r)
				return
			}
			w.Header().Set("Sparequeue-Reason", string(llm.ReasonModelCrashed))
			http.Error(w, "crashed", http.StatusBadGateway)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})

	run(t, h)
	waitFor(t, "fails after 3 automatic retries despite step progress", func() bool {
		return get(t, h, "one").Phase == queue.Failed
	})
	job := get(t, h, "one")
	if len(job.Tries) != 4 { // 1st try + 3 automatic retries
		t.Fatalf("expected 4 total tries (1 + 3 retries), got %d: %+v", len(job.Tries), job.Tries)
	}
	for _, tr := range job.Tries {
		if tr.Code != llm.ReasonModelCrashed {
			t.Fatalf("expected model_crashed, got %+v", tr)
		}
	}
}

func TestWantedModelFailsCleanlyWithTwoMachines(t *testing.T) {
	h := testHub(t)
	h.Rest = 10 * time.Millisecond
	h.Config.Limits.Attempts = 3
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}, {Name: "w2", Slots: 1}}
	if err := h.Store.Add(t.Context(), queue.New{Name: "pinned", Kind: taskKind, Model: "model-a", Brief: []byte("go")}); err != nil {
		t.Fatal(err)
	}

	connectCustom(t, h, "w1", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available"}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Sparequeue-Reason", string(llm.ReasonSandboxFailed))
			http.Error(w, "sandbox failed", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	connectCustom(t, h, "w2", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-b","state":"available"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})

	run(t, h)
	waitFor(t, "wanted-model job fails after 3 retries despite w2 online", func() bool {
		return get(t, h, "pinned").Phase == queue.Failed
	})
	job := get(t, h, "pinned")
	if len(job.Tries) != 4 || job.Tries[0].Code != llm.ReasonSandboxFailed {
		t.Fatalf("unexpected tries: %+v", job.Tries)
	}
}

func TestContextFullMovesToLargerContextOrFails(t *testing.T) {
	// Case 1: w1 (8k) hits context_full -> w2 (32k) finishes the job.
	h := testHub(t, "big-ctx")
	h.Rest = 10 * time.Millisecond
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}, {Name: "w2", Slots: 1}}

	connectCustom(t, h, "w1", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available","context":256}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			http.Error(w, `{"error":{"type":"exceed_context_size_error"}}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	connectCustom(t, h, "w2", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-b","state":"available","context":32768}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			(&fake.Server{Script: fake.Steps(read, finish)}).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h)
	waitFor(t, "big-ctx finishes on w2", func() bool { return get(t, h, "big-ctx").Phase == queue.Done })

	// Case 2: only 8k machine connected -> fails immediately with plain context sentence.
	h2 := testHub(t, "too-big")
	h2.Rest = 10 * time.Millisecond
	h2.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}}
	connectCustom(t, h2, "w1", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"model-a","state":"available","context":256}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			http.Error(w, `{"error":{"type":"exceed_context_size_error"}}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h2)
	waitFor(t, "too-big fails immediately", func() bool { return get(t, h2, "too-big").Phase == queue.Failed })
	job := get(t, h2, "too-big")
	if len(job.Tries) != 1 || job.Tries[0].Code != llm.ReasonContextFull || !strings.Contains(job.Diagnosis, "larger context") {
		t.Fatalf("unexpected context_full failure: %+v", job)
	}
}
