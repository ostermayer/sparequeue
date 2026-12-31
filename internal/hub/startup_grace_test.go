package hub

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
)

type jobPrefState struct {
	PreferWorker   string `json:"prefer_worker"`
	SameMachineTry int    `json:"same_machine_try"`
	RetryHint      string `json:"retry_hint"`
}

func readJobPrefState(t *testing.T, queueDir, jobName string) jobPrefState {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(queueDir, "jobs", jobName, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var st jobPrefState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	return st
}

func enrollPoolWorker(t *testing.T, store *pool.Store, name string, now time.Time) {
	t.Helper()
	tok, _, _, err := store.CreateInvite(name, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := pool.ParseInvite(tok)
	if err != nil {
		t.Fatal(err)
	}
	sInv, err := store.BurnInvite(inv.Secret, name, "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	wStore, err := pool.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key, err := wStore.HubKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPending(sInv, name, "127.0.0.1", key.Public, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AcceptPending(name, "123456", nil, now); err != nil {
		t.Fatal(err)
	}
}

func TestStartupGracePreservesEnrolledPreferenceFor30s(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	store, err := queue.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	store.Now = func() time.Time { return now }
	// Set up job-pref first with PreferWorker="w1", SameMachineTry=1, RetryHint != "".
	addWaitingTask(t, store, "job-pref", "m")
	c, err := store.ClaimNextFor("m", "w1", false)
	if err != nil || c == nil || c.Name != "job-pref" {
		t.Fatalf("claim job-pref: %v %v", c, err)
	}
	if _, err := c.SettleOutcome(queue.Outcome{Worker: "w1", Code: llm.ReasonCutOff, MaxRetries: 3, EligibleWorkers: 2}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if ps := readJobPrefState(t, dir, "job-pref"); ps.PreferWorker != "w1" || ps.SameMachineTry != 1 || ps.RetryHint == "" {
		t.Fatalf("setup job-pref state unexpected: %+v", ps)
	}
	// Set up job-other with PreferWorker="" and ExcludeWorkers=["w2"].
	addWaitingTask(t, store, "job-other", "m")
	c2, err := store.ClaimNextFor("m", "w2", false)
	if err != nil || c2 == nil || c2.Name != "job-other" {
		t.Fatalf("claim job-other: %v %v", c2, err)
	}
	if _, err := c2.SettleOutcome(queue.Outcome{Worker: "w2", Code: llm.ReasonModelCrashed, MaxRetries: 3, EligibleWorkers: 2}); err != nil {
		t.Fatal(err)
	}
	c2.Close()

	stateDir := t.TempDir()
	pStore, err := pool.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := pStore.SetListen("127.0.0.1:7429", false); err != nil {
		t.Fatal(err)
	}
	enrollPoolWorker(t, pStore, "w1", now)
	enrollPoolWorker(t, pStore, "w2", now)

	h := &Hub{
		Config: config.Hub{Limits: config.Limits{Attempts: 3}},
		Paths:  config.Paths{State: stateDir, Run: t.TempDir()},
		Store:  store,
		Out:    &bytes.Buffer{},
		Now:    func() time.Time { return now },
	}
	b := newBoardWithClock(nil, h.now)
	b.add("w1")
	b.add("w2")
	rt := &poolRuntime{hub: h, board: b, store: pStore, ctx: t.Context()}

	// 1. At hub start (t=0), w1 has not connected yet: checkPreferences must keep PreferWorker, SameMachineTry, RetryHint.
	h.checkPreferences(b, rt)
	ps := readJobPrefState(t, dir, "job-pref")
	if ps.PreferWorker != "w1" || ps.SameMachineTry != 1 || ps.RetryHint == "" {
		t.Fatalf("at t=0 checkPreferences cleared w1 preference: %+v", ps)
	}

	// 2. w2 connects at t=15s (<30s). w2's claim must NOT clear w1's preference on job-pref,
	//    AND w2 MUST still claim job-other (w1 counts as able for its own preference only!).
	now = now.Add(15 * time.Second)
	b.setStatus("w2", llm.Status{Model: "m", State: llm.Ready})
	gotOther, err := h.nextClaim("w2", "m", false, 8192, b, rt)
	if err != nil || gotOther == nil || gotOther.Name != "job-other" {
		if gotOther != nil {
			gotOther.Close()
		}
		t.Fatalf("at t=15s w2 should claim job-other (w1 only counts for own preference): got=%v err=%v", gotOther, err)
	}
	gotOther.Close()
	// Hold job-other locked so nextClaim examines job-pref directly.
	hold, err := h.Store.ClaimNextFor("m", "w2", false)
	if err != nil || hold == nil || hold.Name != "job-other" {
		t.Fatalf("hold job-other: %v %v", hold, err)
	}
	defer hold.Close()

	gotPref, err := h.nextClaim("w2", "m", false, 8192, b, rt)
	if err != nil || gotPref != nil {
		if gotPref != nil {
			gotPref.Close()
		}
		t.Fatalf("at t=15s w2 unexpectedly claimed job-pref: %v err=%v", gotPref, err)
	}
	ps = readJobPrefState(t, dir, "job-pref")
	if ps.PreferWorker != "w1" || ps.SameMachineTry != 1 || ps.RetryHint == "" {
		t.Fatalf("at t=15s w2 claim cleared w1 preference: %+v", ps)
	}

	// 3. At t=30s (grace expired), w2's claim MUST clear w1's preference and claim job-pref.
	now = now.Add(15 * time.Second)
	gotPref, err = h.nextClaim("w2", "m", false, 8192, b, rt)
	if err != nil || gotPref == nil || gotPref.Name != "job-pref" {
		if gotPref != nil {
			gotPref.Close()
		}
		t.Fatalf("at t=30s w2 should claim job-pref: got=%v err=%v", gotPref, err)
	}
	gotPref.Close()
	ps = readJobPrefState(t, dir, "job-pref")
	if ps.PreferWorker != "" || ps.SameMachineTry != 0 || ps.RetryHint != "" {
		t.Fatalf("at t=30s preference not cleared: %+v", ps)
	}

	// 4. checkPreferences at t=30s also clears an unconnected enrolled worker's preference.
	addWaitingTask(t, store, "job-late", "m")
	c3, err := store.ClaimNextFor("m", "w1", false)
	if err != nil || c3 == nil {
		t.Fatalf("claim job-late: %v %v", c3, err)
	}
	if _, err := c3.SettleOutcome(queue.Outcome{Worker: "w1", Code: llm.ReasonCutOff, MaxRetries: 3, EligibleWorkers: 2}); err != nil {
		t.Fatal(err)
	}
	c3.Close()
	h.checkPreferences(b, rt)
	psLate := readJobPrefState(t, dir, "job-late")
	if psLate.PreferWorker != "" || psLate.SameMachineTry != 0 || psLate.RetryHint != "" {
		t.Fatalf("at t=30s checkPreferences did not clear preference: %+v", psLate)
	}

	// 5. If an enrolled worker HAS connected and then went Gone within 30s, grace no longer applies.
	b2 := newBoardWithClock(nil, h.now)
	b2.add("w1")
	b2.add("w2")
	rt2 := &poolRuntime{hub: h, board: b2, store: pStore, ctx: t.Context()}
	addWaitingTask(t, store, "job-dropped", "m")
	c4, err := store.ClaimNextFor("m", "w1", false)
	if err != nil || c4 == nil {
		t.Fatalf("claim job-dropped: %v %v", c4, err)
	}
	if _, err := c4.SettleOutcome(queue.Outcome{Worker: "w1", Code: llm.ReasonCutOff, MaxRetries: 3, EligibleWorkers: 2}); err != nil {
		t.Fatal(err)
	}
	c4.Close()
	now = now.Add(5 * time.Second)
	b2.setStatus("w1", llm.Status{Model: "m", State: llm.Ready})
	b2.setStatus("w1", llm.Status{State: llm.Gone})
	b2.setStatus("w2", llm.Status{Model: "m", State: llm.Ready})
	h.checkPreferences(b2, rt2)
	psDrop := readJobPrefState(t, dir, "job-dropped")
	if psDrop.PreferWorker != "" || psDrop.SameMachineTry != 0 || psDrop.RetryHint != "" {
		t.Fatalf("already-connected worker that went Gone kept preference: %+v", psDrop)
	}
}
