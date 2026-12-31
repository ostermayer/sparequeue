package hub

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func TestFlappingMachineStaysOut(t *testing.T) {
	b := newBoardWithClock([]config.Machine{{Name: "w"}}, time.Now)
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	for _, j := range []string{"a", "b", "a"} {
		b.recordFailure("w", j, llm.ReasonWorkerLost)
	}
	if !b.isQuarantined("w") {
		t.Fatal("not out")
	}
	b.setStatus("w", llm.Status{State: llm.Gone})
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	if !b.isQuarantined("w") {
		t.Error("a short connection loss brought the bad machine back")
	}
}

func TestLoadingIsNoRestart(t *testing.T) {
	b := newBoardWithClock([]config.Machine{{Name: "w"}}, time.Now)
	for _, j := range []string{"a", "b", "a"} {
		b.recordFailure("w", j, llm.ReasonNoProgress)
	}
	b.setStatus("w", llm.Status{State: llm.Loading, Model: "m"})
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	if !b.isQuarantined("w") {
		t.Error("loading a model brought the bad machine back")
	}
}

func TestQuarantineReconnectRequiresTenContinuousMinutes(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	now := base
	b := newBoardWithClock([]config.Machine{{Name: "w"}}, func() time.Time { return now })
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	for _, j := range []string{"a", "b", "a"} {
		b.recordFailure("w", j, llm.ReasonWorkerLost)
	}

	// Go Gone, then return Available -> stays out for 10m with detail explaining why.
	b.setStatus("w", llm.Status{State: llm.Gone})
	now = base.Add(time.Minute)
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	ms := b.snapshotMachines()
	if !b.isQuarantined("w") || !strings.Contains(ms[0].Detail, "stays out for 10m") {
		t.Fatalf("expected quarantine detail with 10m soak: %+v", ms)
	}

	// Dropping to Loading at +5m resets the 10m stability streak.
	now = base.Add(6 * time.Minute)
	b.setStatus("w", llm.Status{State: llm.Loading, Model: "m"})
	b.setStatus("w", llm.Status{State: llm.Asleep, Model: "m"})
	now = base.Add(15 * time.Minute) // only 9m since restart of streak
	b.setStatus("w", llm.Status{State: llm.Asleep, Model: "m"})
	if !b.isQuarantined("w") {
		t.Fatal("returned before 10 uninterrupted minutes")
	}
	// At +16m (10 full minutes of Asleep/Available), machine comes back automatically.
	now = base.Add(16 * time.Minute)
	b.setStatus("w", llm.Status{State: llm.Available, Model: "m"})
	if b.isQuarantined("w") {
		t.Fatal("did not recover after 10 uninterrupted minutes")
	}
}

func TestStalledTimerIgnoresWorkingLoadingBriefPauseAndPausedHub(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}}
	var notes []string
	h.Notify = func(_ context.Context, msg string) { notes = append(notes, msg) }

	_ = h.Store.Add(t.Context(), queue.New{Name: "queued", Kind: taskKind, Brief: []byte("wait")})
	b := newBoardWithClock(h.Config.Workers, h.Now)

	// Job waits 1 hour while worker is Working, then Loading: NO stalled alert.
	b.setStatus("w1", llm.Status{State: llm.Working, Model: "m1"})
	t1 := base.Add(time.Hour)
	now.Store(&t1)
	h.checkAlerts(t.Context(), b, nil)
	b.setStatus("w1", llm.Status{State: llm.Loading, Model: "m1"})
	t2 := t1.Add(time.Minute)
	now.Store(&t2)
	h.checkAlerts(t.Context(), b, nil)

	// Brief 2-minute pause on battery does NOT fire immediately even though job is >1h old.
	b.setStatus("w1", llm.Status{State: llm.Paused, Model: "m1"})
	h.checkAlerts(t.Context(), b, nil)
	t3 := t2.Add(2 * time.Minute)
	now.Store(&t3)
	h.checkAlerts(t.Context(), b, nil)
	if len(notes) != 0 {
		t.Fatalf("false stalled alert on busy/loading/brief pause: %v", notes)
	}

	// Returning to Available resets timer; then user-paused hub suppresses alerts even past 10m.
	b.setStatus("w1", llm.Status{State: llm.Available, Model: "m1"})
	h.checkAlerts(t.Context(), b, nil)
	b.setStatus("w1", llm.Status{State: llm.Gone})
	b.claims.Lock()
	b.paused = true
	b.claims.Unlock()
	t4 := t3.Add(15 * time.Minute)
	now.Store(&t4)
	h.checkAlerts(t.Context(), b, nil)
	if len(notes) != 0 {
		t.Fatalf("paused hub raised stalled alert: %v", notes)
	}

	// Unpause hub with worker Gone for 11 continuous minutes -> fires once.
	b.claims.Lock()
	b.paused = false
	b.claims.Unlock()
	h.checkAlerts(t.Context(), b, nil)
	t5 := t4.Add(11 * time.Minute)
	now.Store(&t5)
	h.checkAlerts(t.Context(), b, nil)
	if len(notes) != 1 || notes[0] != NotifyJobStalled {
		t.Fatalf("expected 1 stalled alert after 11m continuous absence, got %v", notes)
	}
}

func TestLaterFailuresNotifyAndNeverRepeatAcrossRestart(t *testing.T) {
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	var now atomic.Pointer[time.Time]
	now.Store(&base)

	h := testHub(t)
	h.Now = func() time.Time { return *now.Load() }
	h.Store.Now = h.Now
	h.Config.Workers = []config.Machine{{Name: "w1", Slots: 1}, {Name: "w2", Slots: 1}}
	var mu sync.Mutex
	var notes []string
	h.Notify = func(_ context.Context, msg string) {
		mu.Lock()
		notes = append(notes, msg)
		mu.Unlock()
	}

	failJob := func(name string) {
		_ = h.Store.Add(t.Context(), queue.New{Name: name, Kind: taskKind, Brief: []byte("b")})
		c, err := h.Store.ClaimNext("m1")
		if err != nil || c == nil {
			t.Fatalf("claim %s: %v %v", name, c, err)
		}
		_, _ = c.SettleOutcome(queue.Outcome{Worker: "w1", Code: llm.ReasonLimitReached, ForceFail: true})
		_ = c.Close()
	}

	b := newBoardWithClock(h.Config.Workers, h.Now)
	failJob("f1")
	h.checkAlerts(t.Context(), b, nil) // notifies #1
	// Within 10 minutes, f2 fails -> waits for the next notification.
	t5m := base.Add(5 * time.Minute)
	now.Store(&t5m)
	failJob("f2")
	h.checkAlerts(t.Context(), b, nil)
	if len(notes) != 1 {
		t.Fatalf("expected coalesced 1 notification within 10m, got %v", notes)
	}

	// Hub restart: f1 and f2 are still unopened -> f2 is reported once, f1 not again.
	b2 := newBoardWithClock(h.Config.Workers, h.Now)
	h.restoreAlerts(b2)
	t1h := base.Add(time.Hour)
	now.Store(&t1h)
	h.checkAlerts(t.Context(), b2, nil)
	if len(notes) != 2 {
		t.Fatalf("f2 stayed silent after the restart: %v", notes)
	}
	h.checkAlerts(t.Context(), b2, nil)
	if len(notes) != 2 {
		t.Fatalf("re-notified after restart for same failures: %v", notes)
	}

	// 2 hours later, f3 fails while f1 & f2 are STILL unopened -> notifies #3!
	t2h := base.Add(2 * time.Hour)
	now.Store(&t2h)
	failJob("f3")
	h.checkAlerts(t.Context(), b2, nil)
	if len(notes) != 3 {
		t.Fatalf("later failure stayed silent: got %v", notes)
	}

	// Second bad machine 2 hours after first bad machine also notifies separately.
	for _, j := range []string{"a", "b", "a"} {
		b2.recordFailure("w1", j, llm.ReasonModelCrashed)
	}
	h.checkAlerts(t.Context(), b2, nil) // machine note #1
	t4h := base.Add(4 * time.Hour)
	now.Store(&t4h)
	for _, j := range []string{"c", "d", "c"} {
		b2.recordFailure("w2", j, llm.ReasonModelCrashed)
	}
	h.checkAlerts(t.Context(), b2, nil) // machine note #2
	if len(notes) != 5 || notes[3] != NotifyMachineProblem || notes[4] != NotifyMachineProblem {
		t.Fatalf("expected separate notifications for 2nd bad machine hours later: %v", notes)
	}
}

func TestPinnedWorkerHoldsFakeHugeContextAndDamagedAlerts(t *testing.T) {
	// User-pinned worker holds even if worker goes Gone and ClearPreferWorker runs.
	h := testHub(t, "pin")
	c, err := h.Store.ClaimNext("m1")
	if err != nil || c == nil {
		t.Fatal(err)
	}
	_, _ = c.SettleOutcome(queue.Outcome{Worker: "w1", Code: llm.ReasonLimitReached, ForceFail: true})
	_ = c.Close()
	if err := h.Store.RetryWith("pin", queue.RetryOptions{Worker: "w2"}); err != nil {
		t.Fatal(err)
	}
	_ = h.Store.ClearPreferWorker("w2")
	if stolen, err := h.Store.ClaimNextWith(queue.ClaimOptions{Worker: "w1", Model: "m1"}); err != nil || stolen != nil {
		t.Fatalf("w1 stole job pinned to w2: %+v %v", stolen, err)
	}
	if okClaim, err := h.Store.ClaimNextWith(queue.ClaimOptions{Worker: "w2", Model: "m1"}); err != nil || okClaim == nil {
		t.Fatalf("w2 could not claim its pinned job: %+v %v", okClaim, err)
	} else {
		_ = okClaim.Close()
	}

	// Lying worker reporting 1M context + context_full on tiny request becomes machine_problem,
	// does NOT poison MinContext, and healthy w2 (8k) finishes the job.
	h2 := testHub(t, "r7-job")
	h2.Rest = 10 * time.Millisecond
	h2.Config.Workers = []config.Machine{{Name: "liar", Slots: 1}, {Name: "honest", Slots: 1}}
	var liarHit atomic.Bool
	connectCustom(t, h2, "liar", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"m1","state":"available","context":1000000}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			liarHit.Store(true)
			http.Error(w, `{"error":{"type":"exceed_context_size_error"}}`, http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	run(t, h2)
	waitFor(t, "liar hit once", func() bool { return liarHit.Load() })
	connectCustom(t, h2, "honest", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/status" {
			_, _ = w.Write([]byte(`{"model":"m2","state":"available","context":8192}`))
			return
		}
		if r.URL.Path == "/v1/chat/completions" {
			(&fake.Server{Script: fake.Steps(read, finish)}).ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	waitFor(t, "r7-job finished by honest", func() bool { return get(t, h2, "r7-job").Phase == queue.Done })
	if job := get(t, h2, "r7-job"); len(job.Tries) == 0 || job.Tries[0].Code != llm.ReasonMachineProblem {
		t.Fatalf("expected fake context_full reclassified as machine_problem, got %+v", job.Tries)
	}

	// Damaged hub-alerts.json is moved aside with one log line.
	h3 := testHub(t)
	out := &syncBuffer{}
	h3.Out = out
	if err := os.WriteFile(filepath.Join(h3.Paths.State, alertsFile), []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	b3 := newBoardWithClock(nil, time.Now)
	h3.restoreAlerts(b3)
	if !strings.Contains(out.String(), "Moved damaged hub alerts to ") {
		t.Fatalf("expected quarantine log line for damaged hub-alerts.json, got %q", out.String())
	}
	matches, _ := filepath.Glob(filepath.Join(h3.Paths.State, "hub-alerts.json.corrupt-*"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 quarantined alerts file, got %v", matches)
	}
}
