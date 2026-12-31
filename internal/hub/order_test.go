package hub

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
)

func testHubOrderSetup(t *testing.T, workers []config.Machine, clock *time.Time) (*Hub, *board, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	dir := t.TempDir()
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return *clock
	}
	store.Now = nowFn
	h := &Hub{
		Config: config.Hub{Workers: workers, Limits: config.DefaultLimits},
		Paths:  config.Paths{State: dir, Run: filepath.Join(dir, "run")},
		Store:  store,
		Out:    &bytes.Buffer{},
		Now:    nowFn,
	}
	b := newBoardWithClock(workers, nowFn)
	return h, b, &mu
}

func addWaitingTask(t *testing.T, store *queue.Store, name, model string) {
	t.Helper()
	k, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), queue.New{Name: name, Kind: k, Model: model, Brief: []byte("hello")}); err != nil {
		t.Fatal(err)
	}
}

func TestMachineOrderPriorityAndFallbacks(t *testing.T) {
	now := time.Date(2026, 12, 29, 21, 0, 0, 0, time.UTC)
	workers := []config.Machine{{Name: "fast", Slots: 1}, {Name: "slow", Slots: 1}}
	h, b, mu := testHubOrderSetup(t, workers, &now)

	b.setStatus("fast", llm.Status{State: llm.Available, Model: "m1", Context: 65536})
	b.setStatus("slow", llm.Status{State: llm.Available, Model: "m1", Context: 65536})
	addWaitingTask(t, h.Store, "j1", "")

	claim := func(worker, model string, ctxSize int) *queue.Claim {
		t.Helper()
		allow := func(w, mod string) bool { ok, _ := h.allowsModel(w, mod, nil); return ok }
		c, err := h.Store.ClaimNextWith(queue.ClaimOptions{
			Worker: worker, Model: model, Context: ctxSize,
			YieldToHigher: func(jobName, wanted string, minCtx int, excl []string) bool {
				return b.shouldYield(jobName, worker, wanted, minCtx, excl, allow, func(w string) int {
					return h.workerSlots(w, nil)
				}, DefaultOrderHold)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if c != nil {
			b.clearClaimable(c.Name)
		}
		return c
	}

	// 1. Two machines free: slow yields, fast gets it.
	if c := claim("slow", "m1", 65536); c != nil {
		c.Close()
		t.Fatal("slow should yield while fast is free")
	}
	c := claim("fast", "m1", 65536)
	if c == nil || c.Name != "j1" {
		t.Fatalf("fast should claim j1, got %v", c)
	}
	// Mark j1 running on fast -> fast is full (1 slot busy), so slow takes j2 at once.
	endFast := b.begin("fast", "j1", "m1")
	addWaitingTask(t, h.Store, "j2", "")
	c2 := claim("slow", "m1", 65536)
	if c2 == nil || c2.Name != "j2" {
		t.Fatalf("slow should take j2 immediately while fast is full, got %v", c2)
	}
	c2.Close()
	endFast()
	c.Close()
	_ = h.Store.Remove("j1")
	_ = h.Store.Remove("j2")

	// 2. First offline, quarantined, paused, or wrong model -> second takes it at once.
	for _, tc := range []struct {
		name string
		prep func()
	}{
		{"offline", func() { b.setStatus("fast", llm.Status{State: llm.Gone}) }},
		{"paused", func() { b.setStatus("fast", llm.Status{State: llm.Paused, Model: "m1", Context: 65536}) }},
		{"wrong-model", func() { b.setStatus("fast", llm.Status{State: llm.Available, Model: "other", Context: 65536}) }},
		{"quarantined", func() {
			b.setStatus("fast", llm.Status{State: llm.Available, Model: "m1", Context: 65536})
			b.applyQuarantine("fast", llm.ReasonModelCrashed, "bad", now)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.resumeWorker("fast")
			tc.prep()
			jname := "j-" + tc.name
			model := ""
			if tc.name == "wrong-model" {
				model = "m1"
			}
			addWaitingTask(t, h.Store, jname, model)
			got := claim("slow", "m1", 65536)
			if got == nil || got.Name != jname {
				t.Fatalf("%s: slow should claim %s immediately, got %v", tc.name, jname, got)
			}
			got.Close()
			_ = h.Store.Remove(jname)
		})
	}
	b.resumeWorker("fast")
	b.setStatus("fast", llm.Status{State: llm.Available, Model: "m1", Context: 65536})

	// 3. First looks free but never claims -> second takes after 10 seconds.
	addWaitingTask(t, h.Store, "j-hold", "")
	if got := claim("slow", "m1", 65536); got != nil {
		got.Close()
		t.Fatal("slow should yield at t=0")
	}
	mu.Lock()
	now = now.Add(9 * time.Second)
	mu.Unlock()
	if got := claim("slow", "m1", 65536); got != nil {
		got.Close()
		t.Fatal("slow should still yield at t=9s")
	}
	mu.Lock()
	now = now.Add(1 * time.Second)
	mu.Unlock()
	got := claim("slow", "m1", 65536)
	if got == nil || got.Name != "j-hold" {
		t.Fatalf("slow should claim j-hold at t=10s, got %v", got)
	}
	got.Close()
	_ = h.Store.Remove("j-hold")

	// 4. --on WORKER on a new job wins over machine order immediately.
	k, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Store.Add(t.Context(), queue.New{Name: "j-pin", Kind: k, Worker: "slow", Brief: []byte("pinned")}); err != nil {
		t.Fatal(err)
	}
	if gotFast := claim("fast", "m1", 65536); gotFast != nil {
		gotFast.Close()
		t.Fatal("fast must not claim a job pinned --on slow")
	}
	gotPin := claim("slow", "m1", 65536)
	if gotPin == nil || gotPin.Name != "j-pin" {
		t.Fatalf("--on slow should win immediately over fast, got %v", gotPin)
	}
	gotPin.Close()
	_ = h.Store.Remove("j-pin")

	// 5. Paused job with saved session and retry PreferWorker both win over order immediately.
	addWaitingTask(t, h.Store, "j-paused", "")
	// Let fast pause the job with a saved session? Actually let slow pause it while fast is offline,
	// then bring fast back online and verify slow still resumes its own paused session without yielding.
	b.setStatus("fast", llm.Status{State: llm.Gone})
	cp2 := claim("slow", "m1", 65536)
	if cp2 == nil {
		t.Fatal("slow should claim j-paused while fast is offline")
	}
	if err := cp2.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: "assistant", Content: "step 1"}}}); err != nil {
		t.Fatal(err)
	}
	if err := cp2.Pause("slow", "m1", 1); err != nil {
		t.Fatal(err)
	}
	cp2.Close()
	b.setStatus("fast", llm.Status{State: llm.Available, Model: "m1", Context: 65536})
	resumed := claim("slow", "m1", 65536)
	if resumed == nil || resumed.Name != "j-paused" {
		t.Fatalf("saved paused session on slow should win immediately over fast, got %v", resumed)
	}
	// Now fail with PreferWorker="slow" and verify slow reclaims immediately over fast.
	_, err = resumed.SettleOutcome(queue.Outcome{
		Worker: "slow", Model: "m1", Code: llm.ReasonCutOff, Start: now,
		MaxRetries: 3, EligibleWorkers: 2, PreferWorker: "slow",
	})
	if err != nil {
		t.Fatal(err)
	}
	resumed.Close()
	gotPref := claim("slow", "m1", 65536)
	if gotPref == nil || gotPref.Name != "j-paused" {
		t.Fatalf("PreferWorker=slow should win immediately over fast, got %v", gotPref)
	}
	gotPref.Close()
}

func TestMachineOrderPersistenceAndHubRestart(t *testing.T) {
	dir := t.TempDir()
	runDir := filepath.Join(dir, "run")
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	workers := []config.Machine{{Name: "slow", Slots: 1}, {Name: "fast", Slots: 1}}
	order, err := MoveMachineFirst(dir, []string{"slow", "fast"}, "fast")
	if err != nil || !slices.Equal(order, []string{"fast", "slow"}) {
		t.Fatalf("MoveMachineFirst = %v, %v", order, err)
	}
	// New machines go to the end.
	if got := OrderNames([]string{"slow", "fast", "brand-new"}, order); !slices.Equal(got, []string{"fast", "slow", "brand-new"}) {
		t.Fatalf("OrderNames with new machine = %v", got)
	}

	// Start a hub, verify AskStatus returns saved order, stop, restart, and verify order persists.
	for pass := range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		h := &Hub{
			Config: config.Hub{Workers: workers, Limits: config.DefaultLimits},
			Paths:  config.Paths{State: dir, Run: runDir},
			Store:  store,
			Out:    &bytes.Buffer{},
			Poll:   50 * time.Millisecond,
			Rest:   50 * time.Millisecond,
		}
		done := make(chan error, 1)
		go func() { done <- h.Run(ctx) }()
		var ms []Machine
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if m, err := AskStatus(ctx, h.Paths); err == nil {
				ms = m
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if len(ms) != 2 || ms[0].Name != "fast" || ms[1].Name != "slow" {
			cancel()
			<-done
			t.Fatalf("pass %d: unexpected machine order after hub start: %+v", pass, ms)
		}
		if pass == 0 {
			// Live reorder via MoveMachineStep + AskReloadOrder.
			if _, err := MoveMachineStep(dir, []string{"fast", "slow"}, "slow", -1); err != nil {
				cancel()
				<-done
				t.Fatal(err)
			}
			if err := AskReloadOrder(ctx, h.Paths); err != nil {
				cancel()
				<-done
				t.Fatal(err)
			}
			ms2, err := AskStatus(ctx, h.Paths)
			if err != nil || len(ms2) != 2 || ms2[0].Name != "slow" {
				cancel()
				<-done
				t.Fatalf("live reload order failed: %+v %v", ms2, err)
			}
			// Restore fast first before restart check.
			if _, err := MoveMachineFirst(dir, []string{"slow", "fast"}, "fast"); err != nil {
				cancel()
				<-done
				t.Fatal(err)
			}
		}
		cancel()
		<-done
	}
}
