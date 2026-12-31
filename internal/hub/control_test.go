package hub

import (
	"net/http/httptest"
	"testing"
)

func TestHubPauseAndResume(t *testing.T) {
	b := newBoard(nil)
	for _, step := range []struct{ method, path, want string }{{"GET", "/paused", "false"}, {"POST", "/pause", ""}, {"GET", "/paused", "true"}, {"POST", "/resume", ""}, {"GET", "/paused", "false"}} {
		out := httptest.NewRecorder()
		b.ServeHTTP(out, httptest.NewRequest(step.method, step.path, nil))
		if out.Code >= 400 || out.Body.String() != step.want {
			t.Errorf("%s: %d %s", step.path, out.Code, out.Body.String())
		}
	}
}
