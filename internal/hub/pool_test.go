package hub

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func reservePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func TestPoolJoinShowsImmediatelyRunsJobAndRemoveReclaims(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Workers = nil
	log := &syncBuffer{}
	h.Out = log

	pstore, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	addr := reservePort(t)
	if err := pstore.SetListen(addr, false); err != nil {
		t.Fatal(err)
	}
	run(t, h)
	waitFor(t, "hub control socket", func() bool {
		_, err := AskStatus(t.Context(), h.Paths)
		return err == nil
	})

	// Create invite, join worker-a (pending), then approve with matching code.
	token, _, _, err := pstore.CreateInvite("worker-a", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	workerAState := filepath.Join(t.TempDir(), "wa")
	resA, err := pool.StartJoin(t.Context(), workerAState, token, "")
	if err != nil || resA.Pending == nil {
		t.Fatalf("StartJoin A: res=%+v err=%v", resA, err)
	}
	// Pending worker must NOT appear on hub board yet.
	if machines, _ := AskStatus(t.Context(), h.Paths); slices.ContainsFunc(machines, func(m Machine) bool { return m.Name == "worker-a" }) {
		t.Fatal("pending worker appeared on hub board before approval")
	}
	if _, err := AskAcceptWorker(t.Context(), h.Paths, resA.Pending.WorkerName, resA.Pending.Code); err != nil {
		t.Fatal(err)
	}
	if st, _, err := pool.PollPending(t.Context(), workerAState); err != nil || st != "approved" {
		t.Fatalf("PollPending A: st=%q err=%v", st, err)
	}
	// Hub must show worker-a immediately after approval in status and log.
	waitFor(t, "worker-a on board", func() bool {
		machines, _ := AskStatus(t.Context(), h.Paths)
		return slices.ContainsFunc(machines, func(m Machine) bool { return m.Name == "worker-a" })
	})
	if !strings.Contains(log.String(), "Worker worker-a approved and joined the pool") {
		t.Fatalf("missing join log: %s", log.String())
	}

	// Offer worker-a with a hanging final step, then remove worker-a mid-job.
	chatA := &fake.Server{Script: fake.Steps(read, report, hang)}
	workerACtx, workerACancel := context.WithCancel(context.Background())
	defer workerACancel()
	workerADone := make(chan error, 1)
	go func() {
		workerADone <- pool.OfferOverTLS(workerACtx, workerAState, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				fmt.Fprint(w, `{"model":"model-a","state":"ready"}`)
				return
			}
			chatA.ServeHTTP(w, r)
		}))
	}()
	waitFor(t, "finding saved by worker-a", func() bool {
		job, _ := h.Store.Get("one")
		return len(job.Sessions) == 1 && len(job.Sessions[0].Findings) == 1
	})

	// Remove worker-a: must disconnect immediately, leave board, and return job to queue.
	if removed, err := pstore.RemoveWorker("worker-a"); err != nil || !removed {
		t.Fatalf("RemoveWorker: removed=%t err=%v", removed, err)
	}
	if err := AskRemoveWorker(t.Context(), h.Paths, "worker-a"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-workerADone:
	case <-time.After(3 * time.Second):
		t.Fatal("worker-a connection did not close after remove")
	}
	waitFor(t, "worker-a removed from board", func() bool {
		machines, _ := AskStatus(t.Context(), h.Paths)
		return !slices.ContainsFunc(machines, func(m Machine) bool { return m.Name == "worker-a" })
	})

	// Join worker-b, approve it, pin its allowed model to model-a so it can resume the session, and finish the job.
	tokenB, _, _, err := pstore.CreateInvite("worker-b", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	workerBState := filepath.Join(t.TempDir(), "wb")
	resB, err := pool.StartJoin(t.Context(), workerBState, tokenB, "")
	if err != nil || resB.Pending == nil {
		t.Fatalf("StartJoin B: res=%+v err=%v", resB, err)
	}
	if _, err := AskAcceptWorker(t.Context(), h.Paths, resB.Pending.WorkerName, resB.Pending.Code); err != nil {
		t.Fatal(err)
	}
	if st, _, err := pool.PollPending(t.Context(), workerBState); err != nil || st != "approved" {
		t.Fatalf("PollPending B: st=%q err=%v", st, err)
	}
	if err := pstore.SetWorkerModels("worker-b", []string{"model-a"}); err != nil {
		t.Fatal(err)
	}
	chatB := &fake.Server{Script: fake.Steps(read, report, finish)}
	workerBCtx, workerBCancel := context.WithCancel(context.Background())
	defer workerBCancel()
	go func() {
		_ = pool.OfferOverTLS(workerBCtx, workerBState, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				fmt.Fprint(w, `{"model":"model-a","state":"ready"}`)
				return
			}
			chatB.ServeHTTP(w, r)
		}))
	}()
	waitFor(t, "job finished by worker-b", phase(h, "one"))
	job := get(t, h, "one")
	if job.Phase != queue.Done || len(job.Sessions) != 1 || len(job.Sessions[0].Findings) != 1 {
		t.Fatalf("unexpected job state: %+v", job)
	}
}
