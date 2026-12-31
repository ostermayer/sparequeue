package llm_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
)

func TestFinishReasonValidation(t *testing.T) {
	// Only "stop" and "tool_calls" are complete.
	for _, fr := range []string{"stop", "tool_calls"} {
		body := `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"` + fr + `"}]}` + "\n\ndata: [DONE]\n\n"
		ans, err := ask(t, fake.Reply{Raw: body})
		if err != nil || ans.FinishReason != fr {
			t.Fatalf("finish_reason %q: ans=%+v err=%v", fr, ans, err)
		}
	}

	// Cut off in text ("length") -> ErrCutOff.
	textCut := `data: {"choices":[{"delta":{"content":"partial answer"},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n"
	if _, err := ask(t, fake.Reply{Raw: textCut}); !errors.Is(err, llm.ErrCutOff) {
		t.Fatalf("cut off in text: got %v, want ErrCutOff", err)
	}

	// Cut off in the middle of a tool call ("length") -> ErrCutOff.
	callCut := `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"report_finding","arguments":"{\"title\":\"half"}}]}}]}
data: {"choices":[{"delta":{},"finish_reason":"length"}]}
data: [DONE]
`
	if _, err := ask(t, fake.Reply{Raw: callCut}); !errors.Is(err, llm.ErrCutOff) {
		t.Fatalf("cut off in tool call: got %v, want ErrCutOff", err)
	}

	// Unknown finish_reason -> ErrWrongFormat.
	for _, bad := range []string{"content_filter", "unknown_reason"} {
		body := `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"` + bad + `"}]}` + "\n\ndata: [DONE]\n\n"
		if _, err := ask(t, fake.Reply{Raw: body}); !errors.Is(err, llm.ErrWrongFormat) {
			t.Fatalf("finish_reason %q: got %v, want ErrWrongFormat", bad, err)
		}
	}

	// Connection/stream ended without finish_reason -> ErrStreamEnded (worker_lost).
	if _, err := ask(t, fake.Reply{Break: true}); !errors.Is(err, llm.ErrStreamEnded) || llm.ReasonOfError(err) != llm.ReasonWorkerLost {
		t.Fatalf("broken stream: got %v (%s)", err, llm.ReasonOfError(err))
	}
}

func TestReasonCodesWorkerHeadersAndStatusContext(t *testing.T) {
	for _, code := range llm.AllReasons {
		if !code.Valid() || code.Label() == "" {
			t.Fatalf("invalid reason code %q", code)
		}
	}
	if llm.Reason("forged").Valid() {
		t.Fatal("forged reason marked valid")
	}

	// Only worker-reportable codes may affect the diagnosis.
	for _, allowed := range []llm.Reason{llm.ReasonModelCrashed, llm.ReasonSandboxFailed, llm.ReasonPower, llm.ReasonStopped, llm.ReasonMachineProblem} {
		if got := llm.ParseWorkerReason(string(allowed)); got != allowed {
			t.Fatalf("ParseWorkerReason(%q) = %q", allowed, got)
		}
	}
	for _, rejected := range []string{"worker_lost", "limit_reached", "cut_off", "other", "\x1b[31mbad"} {
		if got := llm.ParseWorkerReason(rejected); got != "" {
			t.Fatalf("ParseWorkerReason(%q) = %q, want empty", rejected, got)
		}
	}

	checkWorkerHeaders(t)
}

func workerReasonServer(t *testing.T) *httptest.Server {
	t.Helper()
	// Status sanitizes hostile Reason and negative Context, and preserves valid values.
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			_, _ = w.Write([]byte(`{"model":"m","state":"available","reason":"forged","context":32768}`))
		case "/v1/chat/completions":
			if r.Header.Get("Sparequeue-Kind") != "review" {
				t.Errorf("missing Sparequeue-Kind header: %q", r.Header.Get("Sparequeue-Kind"))
			}
			w.Header().Set("Sparequeue-Reason", string(llm.ReasonModelCrashed))
			http.Error(w, "boom", http.StatusBadGateway)
		case "/finished":
			if r.Header.Get("Sparequeue-Outcome") != "ended" {
				t.Errorf("missing Sparequeue-Outcome header: %q", r.Header.Get("Sparequeue-Outcome"))
			}
			w.WriteHeader(http.StatusNoContent)
		}
	}))
}

func checkWorkerHeaders(t *testing.T) {
	t.Helper()
	srv := workerReasonServer(t)
	defer srv.Close()

	c := client(srv)
	c.Kind = "review"
	st, err := c.Status(t.Context())
	if err != nil || st.Reason != "" || st.Context != 32768 {
		t.Fatalf("Status = %+v, err=%v", st, err)
	}
	if _, err := c.Answer(t.Context(), []llm.Message{{Role: llm.User, Content: "hi"}}, nil); !errors.Is(err, llm.ErrModelCrashed) {
		t.Fatalf("chat error with Sparequeue-Reason: got %v, want ErrModelCrashed", err)
	}
	if err := c.FinishedOutcome(t.Context(), "job-1", "ended"); err != nil {
		t.Fatalf("FinishedOutcome: %v", err)
	}
	// Verify unknown Sparequeue-Reason does not mask 503 ErrBusy.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Sparequeue-Reason", "limit_reached")
		http.Error(w, "busy", http.StatusServiceUnavailable)
	}))
	defer srv2.Close()
	if _, err := client(srv2).Answer(t.Context(), nil, nil); !errors.Is(err, llm.ErrBusy) || strings.Contains(err.Error(), "limit_reached") {
		t.Fatalf("hostile header overrode 503: %v", err)
	}
}
