package hub

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func stoppedClient(h *Hub, stream bool, finished *int) *llm.Client {
	client := h.client("worker-1")
	server := fake.Server{Script: fake.Steps(read, fake.Reply{Break: true})}
	client.HTTP.Transport = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/finished":
			if r.Method == "POST" && r.Header.Get("Sparequeue-Outcome") == "interrupted" {
				*finished++
			}
			w.WriteHeader(204)
		case "/status":
			if stream {
				fmt.Fprint(w, `{"model":"m","state":"inactive"}`)
			} else {
				w.WriteHeader(502)
			}
		default:
			if stream {
				server.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Sparequeue-Reason", "stopped")
			http.Error(w, "stop", 503)
		}
	})
	return client
}

func TestDeliberateStopPreservesSession(t *testing.T) {
	for _, stream := range []bool{true, false} {
		h := testHub(t, "job")
		b := routingBoard(h)
		finished := 0
		client := stoppedClient(h, stream, &finished)
		_, _, retry, err := h.workNext(t.Context(), "worker-1", "m", true, client, b)
		j := get(t, h, "job")
		if err != nil || !retry || finished != 1 || j.Phase != queue.Waiting || len(j.Tries) != 0 || b.otherJobsFailedOnMachine("worker-1", "other") {
			t.Fatalf("stream %v: %+v, %d acknowledgments, %v", stream, j, finished, err)
		}
		if stream && (len(j.Sessions) != 1 || j.Sessions[0].Steps != 1) {
			t.Fatal("missing saved step")
		}
	}
}

func TestDeliberateStopsYieldAfterThree(t *testing.T) {
	h := testHub(t, "job")
	b := routingBoard(h)
	finished := 0
	client := stoppedClient(h, false, &finished)
	for i := range 3 {
		if worked, _, _, err := h.workNext(t.Context(), "worker-1", "m", true, client, b); !worked || err != nil {
			t.Fatalf("stop %d: %v %v", i, worked, err)
		}
	}
	if worked, _, _, _ := h.workNext(t.Context(), "worker-1", "m", true, client, b); worked || finished != 3 {
		t.Fatal("fourth stop blocked a healthy worker")
	}
	if !runReply(t, h, b, "worker-2", fake.Steps(read, finish)) || get(t, h, "job").Phase != queue.Done {
		t.Fatal("worker-2 could not take over")
	}
}
