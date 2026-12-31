package worker

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSessionRequiresTheSameModel(t *testing.T) {
	p := newProxy("new", 1)
	request := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	request.Header.Set("Sparequeue-Model", "old")
	out := httptest.NewRecorder()
	p.ServeHTTP(out, request)
	if out.Code != http.StatusConflict {
		t.Fatalf("changed model status %d", out.Code)
	}
}
