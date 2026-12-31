package hub

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/queue"
)

type testHTTP func(http.ResponseWriter, *http.Request)

func (f testHTTP) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f(w, r)
	return w.Result(), nil
}

func TestPauseWaitsForSameModel(t *testing.T) {
	for _, stream := range []bool{false, true} {
		h := testHub(t, "one")
		h.Config.Limits.Attempts = 1
		c := h.client("worker-1")
		var calls atomic.Int32
		server := fake.Server{Script: fake.Steps(read)}
		c.HTTP.Transport = testHTTP(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/status":
				fmt.Fprint(w, `{"model":"a","state":"paused"}`)
			case "/finished":
				w.WriteHeader(204)
			default:
				if calls.Add(1) == 1 {
					server.ServeHTTP(w, r)
					return
				}
				if stream {
					fmt.Fprint(w, "data: ")
				} else {
					http.Error(w, "paused", 503)
				}
			}
		})
		b := newBoard(h.Config.Workers)
		_, _, retry, err := h.workNext(t.Context(), "worker-1", "a", false, c, b)
		if err != nil || !retry {
			t.Errorf("stream=%t: retry=%v err=%v", stream, retry, err)
		}
		store, err := queue.Open(h.Paths.State)
		if err != nil {
			t.Fatal(err)
		}
		if other, err := store.ClaimNextFor("b", "worker-2", true); err != nil || other != nil {
			if other != nil {
				other.Close()
			}
			t.Errorf("another model claimed a paused job: %v", err)
			continue
		}
		same, err := store.ClaimNextFor("a", "worker-2", true)
		if err != nil || same == nil {
			t.Fatalf("same model: %v", err)
		}
		if same.Log.State().Steps != 1 {
			t.Error("lost the session")
		}
		same.Close()
	}
}
