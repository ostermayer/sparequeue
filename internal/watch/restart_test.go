package watch

import (
	"context"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestWatchServiceRestart(t *testing.T) {
	for _, role := range []Role{Worker, Hub} {
		t.Run(string(role), func(t *testing.T) {
			d, err := os.MkdirTemp("", "r")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(d)
			p := config.Paths{Run: d, State: d}
			src := Source{Paths: p, Config: &config.Config{Worker: &config.Worker{Name: "worker-1"}}}
			sock := worker.ControlSocket(p)
			if role == Hub {
				src.Config.Hub = &config.Hub{}
				src.Store, err = queue.Open(p.State)
				if err != nil {
					t.Fatal(err)
				}
				sock = hub.ControlSocket(p)
			}
			ln, err := transport.Listen(sock)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var n atomic.Int32
			go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch n.Add(1) {
				case 1:
					w.WriteHeader(http.StatusServiceUnavailable)
				case 2:
					w.Write([]byte("{"))
				default:
					if role == Hub {
						w.Write([]byte("[]"))
					} else {
						w.Write([]byte(`{"phase":"available","state":"available"}`))
					}
				}
			}))
			for i := 0; i < 3; i++ {
				got, err := src.Snapshot(ctx)
				if err != nil || got.Running != (i == 2) {
					t.Errorf("reply %d, running %t, %v", i, got.Running, err)
				}
			}
		})
	}
}

func TestProgressForThisWorker(t *testing.T) {
	now := time.Now()
	jobs := []queue.Job{{Name: "job", Sessions: []queue.Session{
		{Worker: "one", Model: "m", Steps: 2},
		{Worker: "one", Model: "m", Steps: 9, Ended: true, Last: now},
		{Worker: "two", Model: "m", Steps: 7, Last: now.Add(time.Minute)},
	}}}
	m := withProgress([]hub.Machine{{Name: "one", Model: "m", State: llm.Working, Jobs: []hub.Running{{Name: "job"}}}}, jobs)
	if m[0].Jobs[0].Steps != 2 {
		t.Fatal(m)
	}
}
