package worker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/pool"
)

func TestJoinEndpointRequiresPublicFlag(t *testing.T) {
	c := &control{ctx: t.Context()}
	sec, _, _ := pool.NewSecret()
	fp := strings.Repeat("a", 64)
	for _, addr := range []string{"198.51.100.10:7429", "hub.example.com:7429"} {
		tok, err := pool.EncodeInvite(pool.Invite{Address: addr, Fingerprint: fp, Secret: sec})
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"invite": tok, "name": "w1"})
		req := httptest.NewRequest(http.MethodPost, "/join", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		c.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not on a private network") {
			t.Fatalf("addr=%s without public=true: status=%d body=%q", addr, rec.Code, rec.Body.String())
		}
	}
}
