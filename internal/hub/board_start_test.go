package hub

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func writeBoardPool(t *testing.T, h *Hub, workers ...pool.EnrolledWorker) {
	t.Helper()
	if _, err := pool.Open(h.Paths.State); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.Paths.State, "pool", "hub.json")
	if err := files.WriteJSON(path, pool.HubState{Workers: workers}); err != nil {
		t.Fatal(err)
	}
}

func startBoardPool(t *testing.T, h *Hub, b *board) *poolRuntime {
	t.Helper()
	h.Poll = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	rt, err := h.startPool(ctx, b, &wg)
	if err != nil {
		cancel()
		wg.Wait()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		rt.close()
		wg.Wait()
	})
	return rt
}

func TestPoolStartsWithAllWorkersOrderAndQuarantine(t *testing.T) {
	now := time.Now()
	h, b, _ := testHubOrderSetup(t, []config.Machine{{Name: "local"}}, &now)
	writeBoardPool(t, h, pool.EnrolledWorker{Name: "a"}, pool.EnrolledWorker{Name: "z"})
	if err := SaveMachineOrder(h.Paths.State, []string{"z", "a", "local"}); err != nil {
		t.Fatal(err)
	}
	st := AlertState{Quarantined: map[string]QuarantinedMachine{"a": {Reason: llm.ReasonWorkerLost, At: now}}}
	if err := saveAlertState(h.Paths.State, st); err != nil {
		t.Fatal(err)
	}
	startBoardPool(t, h, b)
	got := b.snapshotMachines()
	if len(got) != 3 || got[0].Name != "z" || got[1].Name != "a" || got[1].State != llm.Problem || got[2].Name != "local" {
		t.Fatalf("pool started with an incomplete board: %+v", got)
	}
}

func TestEnrollmentOrderSurvivesRestart(t *testing.T) {
	now := time.Now()
	h, b, _ := testHubOrderSetup(t, []config.Machine{{Name: "local"}}, &now)
	rt := startBoardPool(t, h, b)
	z, a := pool.EnrolledWorker{Name: "z"}, pool.EnrolledWorker{Name: "a"}
	writeBoardPool(t, h, z)
	rt.server.OnJoin(z)
	writeBoardPool(t, h, a, z)
	rt.server.OnJoin(a)
	saved, err := LoadMachineOrder(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	got := OrderNames([]string{"local", "a", "z"}, saved)
	if !slices.Equal(got, []string{"local", "z", "a"}) {
		t.Fatalf("lost join order: %q", got)
	}
}

func TestOrderDeadlineSurvivesLargeQueue(t *testing.T) {
	now := time.Now()
	b := newBoardWithClock([]config.Machine{{Name: "fast"}, {Name: "slow"}}, func() time.Time { return now })
	for _, name := range []string{"fast", "slow"} {
		b.setStatus(name, llm.Status{Model: "m", State: llm.Available})
	}
	yield := func(i int) bool {
		return b.shouldYield(fmt.Sprintf("j%d", i), "slow", "", 0, nil, nil, nil, DefaultOrderHold)
	}
	if !yield(0) {
		t.Fatal("expected the first job to yield")
	}
	for i := 1; i < 1026; i++ {
		yield(i)
	}
	now = now.Add(DefaultOrderHold)
	for i := range 1026 {
		if yield(i) {
			t.Fatalf("job %d still yields after %s", i, DefaultOrderHold)
		}
	}
}

func TestAlertSaveRetriesUnchangedQuarantine(t *testing.T) {
	now := time.Now()
	h, b, _ := testHubOrderSetup(t, []config.Machine{{Name: "w"}}, &now)
	var sent int
	h.Notify = func(context.Context, string) { sent++ }
	path := filepath.Join(h.Paths.State, alertsFile)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	b.applyQuarantine("w", llm.ReasonMachineProblem, "problem", now)
	h.checkAlerts(t.Context(), b, nil)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	h.checkAlerts(t.Context(), b, nil)
	restarted := newBoard(h.Config.Workers)
	h.restoreAlerts(restarted)
	if !restarted.isQuarantined("w") || sent != 1 {
		t.Fatalf("quarantined=%t, notifications=%d", restarted.isQuarantined("w"), sent)
	}
}

func TestFirstSlotHonorsPeerReservation(t *testing.T) {
	now := time.Now()
	h, b, _ := testHubOrderSetup(t, nil, &now)
	writeBoardPool(t, h, pool.EnrolledWorker{Name: "a"}, pool.EnrolledWorker{Name: "z"})
	store, err := pool.Open(h.Paths.State)
	if err != nil {
		t.Fatal(err)
	}
	h.Poll = time.Hour
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	rt := &poolRuntime{hub: h, board: b, store: store, ctx: ctx, running: &wg, workers: map[string]context.CancelFunc{}}
	var checked bool
	rt.beforeStart = func(name string) {
		if checked {
			return
		}
		checked = true
		p := queue.PausedJob{Name: "job", Worker: "z", Model: "m", At: now}
		if h.pauseShouldExpire(p, b, rt, now, queue.PauseGrace) {
			t.Errorf("%s could clear a fresh reservation before the peer started", name)
		}
	}
	if err := rt.startEnrolled(); err != nil || !checked {
		t.Fatalf("worker startup: checked=%t error=%v", checked, err)
	}
}

func TestOrderTimerCleanupKeepsLiveDeadlines(t *testing.T) {
	now := time.Now()
	b := newBoardWithClock(nil, func() time.Time { return now })
	b.waitForHigher("removed", DefaultOrderHold)
	b.waitForHigher("waiting", DefaultOrderHold)
	now = now.Add(DefaultOrderHold)
	b.waitForHigher("new", DefaultOrderHold)
	b.dropObsoleteTimers([]queue.Job{{Name: "waiting", Phase: queue.Waiting}}, now)
	if len(b.claimableAt) != 2 || b.claimableAt["new"].IsZero() || b.waitForHigher("waiting", DefaultOrderHold) {
		t.Fatalf("wrong timers: %v", b.claimableAt)
	}
}

func TestHubStalledModelAllowance(t *testing.T) {
	now := time.Now()
	h, b, _ := testHubOrderSetup(t, []config.Machine{{Name: "worker", Models: []string{"y"}}}, &now)
	h.Notify = func(context.Context, string) {}
	b.setStatus("worker", llm.Status{State: llm.Available, Model: "x"})
	addWaitingTask(t, h.Store, "job", "x")
	h.checkAlerts(t.Context(), b, nil)
	now = now.Add(stalledJobAfter)
	h.checkAlerts(t.Context(), b, nil)
	st, err := LoadAlertState(h.Paths.State)
	if err != nil || !st.Stalled("job", now) {
		t.Fatalf("missing model allowance stall: %+v, %v", st, err)
	}
	h.Config.Workers[0].Models = []string{"x"}
	h.checkAlerts(t.Context(), b, nil)
	st, err = LoadAlertState(h.Paths.State)
	if err != nil || st.Stalled("job", now) {
		t.Fatalf("model allowance did not clear stall: %+v, %v", st, err)
	}
}
