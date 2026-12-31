package hub

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestPauseReservationLifecycleModelChangeGraceAndRestart(t *testing.T) {
	now := atomic.Pointer[time.Time]{}
	base := time.Date(2026, 12, 29, 19, 0, 0, 0, time.UTC)
	now.Store(&base)

	h := testHub(t, "one")
	h.PauseGrace = 2 * time.Minute
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now

	// Step 0 pause must NOT reserve.
	c0 := h.client("worker-1")
	c0.HTTP.Transport = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprint(w, `{"model":"trap","state":"paused"}`)
			return
		}
		http.Error(w, "paused", 503)
	})
	b := newBoardWithClock(h.Config.Workers, h.Now)
	_, _, _, _ = h.workNext(t.Context(), "worker-1", "trap", false, c0, b)
	if job := get(t, h, "one"); job.Wanted != "" {
		t.Fatalf("0-step hostile pause reserved job: wanted=%q", job.Wanted)
	}

	// Step 1 pause reserves for (worker-1, model-a).
	var calls atomic.Int32
	srv := fake.Server{Script: fake.Steps(read)}
	c1 := h.client("worker-1")
	c1.HTTP.Transport = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			fmt.Fprint(w, `{"model":"model-a","state":"paused"}`)
		case "/finished":
			w.WriteHeader(204)
		default:
			if calls.Add(1) == 1 {
				srv.ServeHTTP(w, r)
				return
			}
			http.Error(w, "paused", 503)
		}
	})
	_, _, retry, err := h.workNext(t.Context(), "worker-1", "model-a", false, c1, b)
	if err != nil || !retry {
		t.Fatalf("pause workNext: retry=%t err=%v", retry, err)
	}
	if job := get(t, h, "one"); job.Wanted != "model-a" {
		t.Fatalf("expected reservation for model-a, got %q", job.Wanted)
	}

	// While worker-1 is connected and Paused with model-a, reservation holds past PauseGrace.
	b.setStatus("worker-1", llm.Status{Model: "model-a", State: llm.Paused})
	t1 := base.Add(10 * time.Minute)
	now.Store(&t1)
	h.reconcilePauses(b, nil)
	if job := get(t, h, "one"); job.Wanted != "model-a" {
		t.Fatalf("connected paused worker lost reservation: wanted=%q", job.Wanted)
	}

	// Changing model ends reservation immediately.
	b.setStatus("worker-1", llm.Status{Model: "model-b", State: llm.Available})
	h.reconcilePauses(b, nil)
	if job := get(t, h, "one"); job.Wanted != "" {
		t.Fatalf("changed model kept reservation: wanted=%q", job.Wanted)
	}

	// Re-reserve, then simulate hub restart with fresh board (worker-1 never reconnects -> expires after PauseGrace).
	claim, err := h.Store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || claim == nil {
		t.Fatalf("reclaim: %v %v", claim, err)
	}
	if err := claim.Pause("worker-1", "model-a", 1); err != nil {
		t.Fatal(err)
	}
	claim.Close()

	restartedBoard := newBoardWithClock(h.Config.Workers, h.Now)
	t2 := t1.Add(time.Minute)
	now.Store(&t2)
	h.reconcilePauses(restartedBoard, nil)
	if job := get(t, h, "one"); job.Wanted != "model-a" {
		t.Fatalf("reservation expired before PauseGrace after restart")
	}
	t3 := t1.Add(3 * time.Minute)
	now.Store(&t3)
	h.reconcilePauses(restartedBoard, nil)
	if job := get(t, h, "one"); job.Wanted != "" {
		t.Fatalf("reservation survived past PauseGrace after restart: wanted=%q", job.Wanted)
	}
}

func TestZeroProgressRetryableBacksOffAndLeavesNoEmptySessions(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Workers = []config.Machine{{Name: "hostile", Slots: 1}}
	h.Poll = 10 * time.Millisecond
	h.Rest = 200 * time.Millisecond

	var n atomic.Int64
	ln, err := transport.Listen(worker.HubSocket(h.Paths, "hostile"))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = transport.Serve(t.Context(), ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/status" {
				fmt.Fprintf(w, `{"model":"m-%d","state":"available"}`, n.Load())
				return
			}
			if r.URL.Path == "/v1/chat/completions" {
				n.Add(1)
				http.Error(w, "the model changed", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}))
	}()

	run(t, h)
	time.Sleep(260 * time.Millisecond)
	job := get(t, h, "one")
	if len(job.Sessions) != 0 {
		t.Fatalf("zero-event 409 claims left %d session files", len(job.Sessions))
	}
	if calls := n.Load(); calls > 3 {
		t.Fatalf("expected backoff on 409 loop (Rest=200ms), got %d calls in 260ms", calls)
	}
}

func TestTurn0ErrTooLongCannotFailJobWhileOtherWorkerOnline(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Limits.AnswerKiB = 1
	h.Config.Limits.Attempts = 2
	h.Config.Workers = []config.Machine{{Name: "hostile", Slots: 1}, {Name: "honest", Slots: 1}}

	last := make(chan struct{})
	var calls atomic.Int32
	connectOversizeWorker(t, h, &calls, last)
	connectPausedAlternative(t, h)
	run(t, h)
	waitFor(t, "both workers seen", func() bool {
		m, _ := AskStatus(t.Context(), h.Paths)
		return slices.ContainsFunc(m, func(x Machine) bool { return x.Name == "honest" && x.State == llm.Paused })
	})
	waitFor(t, "hostile tried >=3 times", func() bool { return calls.Load() >= 3 })
	if job := get(t, h, "one"); job.Phase != queue.Waiting {
		t.Fatalf("turn-0 ErrTooLong failed job while another worker is online: %+v", job)
	}
	close(last)
	waitFor(t, "last attempt settled", phase(h, "one"))
	job := get(t, h, "one")
	if job.Phase != queue.Failed || calls.Load() != 3 || len(job.Tries) != 3 || !strings.Contains(job.Diagnosis, "retry limit") {
		t.Fatalf("did not stop at the retry limit: %+v", job)
	}
}

func connectPausedAlternative(t *testing.T, h *Hub) {
	t.Helper()
	connectCustom(t, h, "honest", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprint(w, `{"model":"other","state":"paused"}`)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
}

func connectOversizeWorker(t *testing.T, h *Hub, calls *atomic.Int32, last <-chan struct{}) {
	t.Helper()
	connectCustom(t, h, "hostile", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprint(w, `{"model":"m","state":"available"}`)
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			if calls.Add(1) == 3 {
				select {
				case <-last:
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", strings.Repeat("a", 2048))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func TestJoinAndRemoveRaceLeavesNoGhostEntry(t *testing.T) {
	h := testHub(t)
	h.Config.Workers = nil
	pstore, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := pstore.SetListen(reservePort(t), false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := pstore.CreateInvite("w1", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inv, err := pool.ParseInvite(token)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	burned, err := pstore.BurnInvite(inv.Secret, "w1", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pstore.AddPending(burned, "w1", "127.0.0.1", pub, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pstore.AcceptPending("w1", "123456", nil, now); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	b := newBoard(nil)
	rt := &poolRuntime{
		hub:     h,
		board:   b,
		store:   pstore,
		server:  &pool.Server{Store: pstore},
		ctx:     ctx,
		running: &wg,
		workers: map[string]context.CancelFunc{},
	}
	// Simulate removeWorker completing after RedeemInvite but right before startWorker takes rt.mu.
	rt.beforeStart = func(name string) {
		_, _ = pstore.RemoveWorker(name)
		_ = rt.removeWorker(name)
	}
	rt.startWorker("w1", 1)
	cancel()
	wg.Wait()

	rt.mu.Lock()
	_, inMap := rt.workers["w1"]
	rt.mu.Unlock()
	_, _, onBoard := b.snapshot("w1")
	if inMap || onBoard {
		t.Fatalf("ghost worker left behind after join/remove race: inMap=%t onBoard=%t", inMap, onBoard)
	}
}
