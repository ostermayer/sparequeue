package work

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestTurn0TooLongAndIdleDoNotEndSession(t *testing.T) {
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		wantErr error
	}{
		{
			name: "too-long",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", strings.Repeat("a", 2048))
			},
			wantErr: llm.ErrTooLong,
		},
		{
			name: "idle",
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			},
			wantErr: llm.ErrIdle,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			log, err := session.CreateFor(filepath.Join(t.TempDir(), "1.jsonl"), "m", "w1")
			if err != nil {
				t.Fatal(err)
			}
			defer log.Close()
			client := &llm.Client{
				HTTP:      &http.Client{Transport: rewriteTransport{base: srv.URL, rt: srv.Client().Transport}},
				MaxAnswer: 512,
				Idle:      50 * time.Millisecond,
			}
			w := Work{Job: "one", Kind: task, Brief: "hi", Log: log, Client: client, Limits: config.DefaultLimits}
			err = w.Run(t.Context())
			if err == nil {
				t.Fatalf("expected error %v on turn 0, got nil (End=%+v)", tc.wantErr, log.State().End)
			}
			if log.State().End != nil {
				t.Fatalf("turn-0 %s permanently ended session: %+v", tc.name, log.State().End)
			}
		})
	}
}

type rewriteTransport struct {
	base string
	rt   http.RoundTripper
}

func (r rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(r.base, "http://")
	return r.rt.RoundTrip(clone)
}
