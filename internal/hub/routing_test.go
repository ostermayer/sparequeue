package hub

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func routingBoard(h *Hub) *board {
	b := newBoard(h.Config.Workers)
	for _, m := range h.Config.Workers {
		b.setStatus(m.Name, llm.Status{Model: "m", State: llm.Ready})
	}
	return b
}

func failClaim(t *testing.T, h *Hub, worker string, code llm.Reason, quarantine bool) {
	t.Helper()
	c, err := h.Store.ClaimNextFor("m", worker, false)
	if err != nil || c == nil {
		t.Fatalf("claim %s: %v, %v", worker, c, err)
	}
	defer c.Close()
	if _, err := c.SettleOutcome(queue.Outcome{Worker: worker, Code: code, MachineQuarantined: quarantine}); err != nil {
		t.Fatal(err)
	}
}

func runReply(t *testing.T, h *Hub, b *board, name string, script fake.Script) bool {
	t.Helper()
	client := h.client(name)
	server := fake.Server{Script: script}
	client.HTTP.Transport = testHTTP(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			fmt.Fprint(w, `{"model":"m","state":"available"}`)
			return
		}
		server.ServeHTTP(w, r)
	})
	worked, _, _, _ := h.workNext(t.Context(), name, "m", true, client, b)
	return worked
}

func TestAllWorkersExcludedStillClaim(t *testing.T) {
	h := testHub(t, "job")
	b := routingBoard(h)
	for _, name := range []string{"worker-1", "worker-2"} {
		failClaim(t, h, name, llm.ReasonModelCrashed, false)
	}
	if !runReply(t, h, b, "worker-1", fake.Steps(read, finish)) || get(t, h, "job").Phase != queue.Done {
		t.Fatal("both workers excluded each other")
	}
}

func TestClaimRechecksPreference(t *testing.T) {
	for _, st := range []llm.Status{{State: llm.Gone}, {State: llm.Paused, Model: "m"}, {State: llm.Ready, Model: "other"}} {
		h := testHub(t)
		addWaitingTask(t, h.Store, "job", "m")
		b := routingBoard(h)
		failClaim(t, h, "worker-1", llm.ReasonCutOff, false)
		b.setStatus("worker-1", st)
		if !runReply(t, h, b, "worker-2", fake.Steps(fake.Call("finish", map[string]string{"result": "ok"}))) {
			t.Errorf("worker-2 could not claim with preferred worker %+v", st)
		}
	}
}

func TestStartupReleasesGonePreference(t *testing.T) {
	h := testHub(t, "job")
	failClaim(t, h, "worker-1", llm.ReasonNoProgress, false)
	run(t, h)
	waitFor(t, "control ready", func() bool { _, err := AskStatus(t.Context(), h.Paths); return err == nil })
	if j := get(t, h, "job"); j.PreferWorker != "" || j.RetryStatus != "" {
		t.Fatalf("preference survived restart: %+v", j)
	}
}

func TestQuarantineCannotReinstatePreference(t *testing.T) {
	h := testHub(t, "job")
	failClaim(t, h, "worker-1", llm.ReasonNoProgress, true)
	if j := get(t, h, "job"); j.PreferWorker != "" || strings.Contains(j.RetryStatus, "worker-1") {
		t.Fatalf("retry still targets quarantine: %+v", j)
	}
}

func TestWorkerFaultTransfersJob(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply fake.Reply
	}{
		{"unknown context", fake.Reply{Status: 400}},
		{"repeats", fake.Reply{Calls: []llm.Function{read.Calls[0], read.Calls[0]}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := testHub(t, "job")
			h.Config.Limits.Repeats = 1
			b := routingBoard(h)
			runReply(t, h, b, "worker-1", fake.Steps(tc.reply))
			j := get(t, h, "job")
			if j.Phase != queue.Waiting || len(j.Tries) != 1 || j.MinContext != 0 || !b.otherJobsFailedOnMachine("worker-1", "other") {
				t.Fatalf("expected one machine fault: %+v", j)
			}
			if err := h.Store.Recover(); err != nil {
				t.Fatal(err)
			}
			if runReply(t, h, b, "worker-1", fake.Steps(read, finish)) {
				t.Fatal("faulty worker reclaimed the job")
			}
			if !runReply(t, h, b, "worker-2", fake.Steps(read, finish)) || get(t, h, "job").Phase != queue.Done {
				t.Fatalf("alternative worker could not finish: %+v", get(t, h, "job"))
			}
		})
	}
}
