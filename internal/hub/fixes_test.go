package hub

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestHubLockLivesInStateAcrossDifferentRunDirs(t *testing.T) {
	h1 := testHub(t)
	run(t, h1)
	waitFor(t, "first hub answers", func() bool { _, err := AskStatus(t.Context(), h1.Paths); return err == nil })

	// A second hub pointing at the same State with a different Run dir must still be rejected.
	h2 := *h1
	h2.Paths.Run = filepath.Join(t.TempDir(), "other-run")
	if err := h2.Run(t.Context()); err == nil {
		t.Fatal("second hub started against the same State folder")
	}
}

func TestPinnedModelsAndPausedOrBusyDoNotFailJob(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Workers = []config.Machine{{Name: "worker-1", Slots: 1, Models: []string{"allowed-model"}}}
	h.Config.Limits.Attempts = 2

	var statusCalls atomic.Int32
	var chatCalls atomic.Int32
	state := atomic.Value{}
	state.Store(string(llm.Paused))
	model := atomic.Value{}
	model.Store("impostor-model")

	ln, err := transport.Listen(worker.HubSocket(h.Paths, "worker-1"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			statusCalls.Add(1)
			fmt.Fprintf(w, `{"model":%q,"state":%q}`, model.Load(), state.Load())
			return
		}
		chatCalls.Add(1)
		http.Error(w, "all slots are busy", http.StatusServiceUnavailable)
	}))
	run(t, h)

	// While paused or advertising unpinned model, worker must not claim or chat.
	waitFor(t, "polled while paused", func() bool { return statusCalls.Load() >= 3 })
	if chatCalls.Load() != 0 {
		t.Fatalf("paused worker received chat requests: %d", chatCalls.Load())
	}
	// Ready with impostor model is still refused by pin.
	state.Store(string(llm.Ready))
	before := statusCalls.Load()
	waitFor(t, "polled impostor", func() bool { return statusCalls.Load() >= before+3 })
	if chatCalls.Load() != 0 {
		t.Fatalf("unpinned model claimed job: %d", chatCalls.Load())
	}
	// Ready with allowed model returning 503 busy must NEVER fail the job even after > Attempts calls.
	model.Store("allowed-model")
	waitFor(t, "busy retries", func() bool { return chatCalls.Load() >= 4 })
	if job := get(t, h, "one"); job.Phase != queue.Waiting {
		t.Fatalf("503 busy failed job: %+v", job)
	}
}

func TestMachineWithRunningJobStaysWorkingBetweenTurns(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Workers = []config.Machine{{Name: "worker-1", Slots: 1}}
	var sawJobHeader, sawFinished atomic.Bool
	ln, err := transport.Listen(worker.HubSocket(h.Paths, "worker-1"))
	if err != nil {
		t.Fatal(err)
	}
	chat := &fake.Server{Script: fake.Steps(read, report, finish)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go transport.Serve(ctx, ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			fmt.Fprint(w, `{"model":"model-a","state":"ready"}`)
		case "/finished":
			if r.Header.Get("Sparequeue-Job") == "one" {
				sawFinished.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			if r.Header.Get("Sparequeue-Job") == "one" {
				sawJobHeader.Store(true)
			}
			chat.ServeHTTP(w, r)
		}
	}))
	run(t, h)
	waitFor(t, "job finished and signal sent", func() bool {
		return phase(h, "one")() && sawJobHeader.Load() && sawFinished.Load()
	})
}

func TestMachineStaysWorkingWhileHanging(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Workers = []config.Machine{{Name: "worker-1", Slots: 1}}
	connect(t, h, "worker-1", "model-a", fake.Steps(hang))
	run(t, h)
	// Even though the fake worker's /status always returns "ready", board must report "working" while job runs.
	waitFor(t, "working while active", func() bool {
		machines, err := AskStatus(t.Context(), h.Paths)
		return err == nil && len(machines) == 1 && len(machines[0].Jobs) == 1 && machines[0].State == llm.Working
	})
}

func TestSingleBadWorkerCannotFailJobWhileOtherWorkerExists(t *testing.T) {
	h := testHub(t, "one")
	h.Config.Limits.Attempts = 2
	// worker-1 always fails with 502 while worker-2 is online (ready) and can take the job.
	var calls atomic.Int32
	connect(t, h, "worker-1", "model-a", func([]llm.Message) fake.Reply {
		calls.Add(1)
		return fake.Reply{Break: true}
	})
	connect(t, h, "worker-2", "model-b", fake.Steps(read, finish))
	run(t, h)
	waitFor(t, "job finished by healthy worker-2", func() bool {
		return get(t, h, "one").Phase == queue.Done
	})
	if calls.Load() > 3 {
		t.Fatalf("bad worker retried too many times: %d", calls.Load())
	}
}
