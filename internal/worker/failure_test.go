package worker

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/llm"
)

func TestRemoteReason(t *testing.T) {
	p := newProxy("local", 1)
	p.contextSize = 8192
	for _, tc := range []struct {
		state llm.MachineState
		code  llm.Reason
	}{{llm.Problem, "model_crashed"}, {llm.Problem, "sandbox_failed"}, {llm.Paused, "power"}, {llm.Paused, ""}, {llm.Available, ""}} {
		p.setReason(tc.state, "private diagnostic", tc.code)
		out := httptest.NewRecorder()
		p.ServeHTTP(out, httptest.NewRequest("GET", "/status", nil))
		var v llm.Status
		if json.Unmarshal(out.Body.Bytes(), &v) != nil || v.Reason != tc.code || v.Context != 8192 || v.State != tc.state || strings.Contains(out.Body.String(), "private") {
			t.Fatal(out.Body.String())
		}
		chat := httptest.NewRecorder()
		p.ServeHTTP(chat, httptest.NewRequest("POST", "/v1/chat/completions", nil))
		if chat.Header().Get("Sparequeue-Reason") != string(tc.code) {
			t.Fatal("missing reason", tc.code)
		}
	}
}
