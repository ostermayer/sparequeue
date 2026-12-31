package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/history"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type fakeHistoryCtrl struct {
	fakeSource
	summary   queue.HistorySummary
	saved     []config.History
	cleared   int
	clearRole watch.Role
}

func (f *fakeHistoryCtrl) HistorySummary(_ context.Context, _ watch.Role) (queue.HistorySummary, error) {
	return f.summary, nil
}

func (f *fakeHistoryCtrl) SaveHistorySettings(_ context.Context, s config.History) error {
	f.saved = append(f.saved, s)
	f.summary.Settings = s
	return nil
}

func (f *fakeHistoryCtrl) ClearHistory(_ context.Context, role watch.Role) (int, error) {
	f.cleared++
	f.clearRole = role
	n := f.summary.Count
	f.summary.Count, f.summary.Unseen, f.summary.Bytes = 0, 0, 0
	return n, nil
}

func TestHistorySettingsViewSteppingAndConfirmHubAndWorker(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)

	// Hub history flow: open with 'h', cycle Keep and Limit, confirm Clear Now.
	hubCtrl := &fakeHistoryCtrl{
		fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Hub, Running: true}},
		summary: queue.HistorySummary{
			Settings: config.History{}, // defaults: 7d, 5 GB
			Count:    5,
			Unseen:   2,
			Bytes:    1_200_000_000,
		},
	}
	st := State{Now: now, Snapshot: hubCtrl.snap}
	st.Handle(t.Context(), KeyHistory, hubCtrl)
	if st.View != ViewHistory {
		t.Fatalf("expected ViewHistory on hub, got %v", st.View)
	}
	for _, sz := range [][2]int{{80, 24}, {40, 20}, {24, 10}} {
		assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], false)
		assertLinesFit(t, Render(st, sz[0], sz[1]), sz[0], sz[1], true)
	}
	plain := strings.Join(Render(st, 80, 24), "\n")
	for _, want := range []string{"History Settings", "1.2 GB", "5 jobs (2 unopened)", "Keep", "7d", "Limit", "5 GB", "Clear Now"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in hub history view:\n%s", want, plain)
		}
	}

	// Step Keep with Left/Right (draft only, saves on Enter): 7d -> 30d -> forever -> 1d.
	for _, want := range []int{30, config.HistoryForever, 1} {
		st.Handle(t.Context(), KeyRight, hubCtrl)
		if st.HistoryDraft.KeepDays != want || len(hubCtrl.saved) != 0 {
			t.Fatalf("draft KeepDays=%d saved=%d, want %d and 0 saves", st.HistoryDraft.KeepDays, len(hubCtrl.saved), want)
		}
	}
	st.Handle(t.Context(), KeyEnter, hubCtrl)
	if st.HistorySettings.KeepDays != 1 || len(hubCtrl.saved) != 1 {
		t.Fatalf("after Enter KeepDays=%d saved=%d, want 1 and 1 save", st.HistorySettings.KeepDays, len(hubCtrl.saved))
	}

	// Move to Limit: 5 GB -> 20 GB -> off -> 500 MB -> 1 GB, then save with Enter.
	st.Handle(t.Context(), KeyDown, hubCtrl)
	for _, want := range []int64{20_000_000_000, config.HistoryLimitOff, 500_000_000, 1_000_000_000} {
		st.Handle(t.Context(), KeyRight, hubCtrl)
		if st.HistoryDraft.LimitBytes != want {
			t.Fatalf("LimitBytes=%d, want %d", st.HistoryDraft.LimitBytes, want)
		}
	}
	st.Handle(t.Context(), KeyEnter, hubCtrl)
	if st.HistorySettings.LimitBytes != 1_000_000_000 || len(hubCtrl.saved) != 2 {
		t.Fatalf("after Enter LimitBytes=%d saved=%d, want 1GB and 2 saves", st.HistorySettings.LimitBytes, len(hubCtrl.saved))
	}

	// Move to Clear Now: Enter asks confirmation with count, size, unopened; n cancels; y clears.
	st.Handle(t.Context(), KeyDown, hubCtrl)
	st.Handle(t.Context(), KeyEnter, hubCtrl)
	if !st.hasConfirm() || hubCtrl.cleared != 0 {
		t.Fatalf("Clear Now did not ask for confirmation")
	}
	confirmRender := strings.Join(Render(st, 80, 24), "\n")
	if !strings.Contains(confirmRender, "Clear 5 jobs (1.2 GB, 2 unopened)?  y yes  n no") {
		t.Fatalf("unexpected hub clear prompt:\n%s", confirmRender)
	}
	st.Handle(t.Context(), KeyNo, hubCtrl)
	if st.hasConfirm() || hubCtrl.cleared != 0 {
		t.Fatalf("cancel failed")
	}
	st.Handle(t.Context(), KeyEnter, hubCtrl)
	st.Handle(t.Context(), KeyYes, hubCtrl)
	if hubCtrl.cleared != 1 || hubCtrl.clearRole != watch.Hub {
		t.Fatalf("cleared=%d role=%v", hubCtrl.cleared, hubCtrl.clearRole)
	}

	// Worker history flow: open with 'h', trigger Clear Now with 'c', check worker confirmation prompt.
	wCtrl := &fakeHistoryCtrl{
		fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker, Running: true}},
		summary:    queue.HistorySummary{Count: 5, Bytes: 4_000},
	}
	wst := State{Now: now, Snapshot: wCtrl.snap}
	wst.Handle(t.Context(), KeyHistory, wCtrl)
	if wst.View != ViewHistory {
		t.Fatalf("expected ViewHistory on worker, got %v", wst.View)
	}
	wst.Handle(t.Context(), KeyContinue, wCtrl)
	wPrompt := strings.Join(Render(wst, 80, 24), "\n")
	if !strings.Contains(wPrompt, "Clear 5 local history entries (4 KB)?  y yes  n no") {
		t.Fatalf("unexpected worker clear prompt:\n%s", wPrompt)
	}
	wst.Handle(t.Context(), KeyYes, wCtrl)
	if wCtrl.cleared != 1 || wCtrl.clearRole != watch.Worker {
		t.Fatalf("worker clear failed: cleared=%d role=%v", wCtrl.cleared, wCtrl.clearRole)
	}
}

func TestLocalHistorySettingsAndClearIntegration(t *testing.T) {
	// Hub real persistence + ClearHistory keeps waiting jobs and model counts.
	hubState := t.TempDir()
	store, err := queue.Open(hubState)
	if err != nil {
		t.Fatal(err)
	}
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Add(t.Context(), queue.New{Name: "ended-job", Kind: task, Brief: []byte("done")})
	_ = store.Add(t.Context(), queue.New{Name: "queued-job", Kind: task, Brief: []byte("wait")})
	claim, err := store.ClaimNext("model-x")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	_ = claim.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{
		Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}},
	}, Tokens: 1}})
	_ = claim.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: "result"}}})
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	_, _ = claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	_ = claim.Close()
	_ = store.MarkText("ended-job", queue.Good, "")

	hubLocal := Local{Store: store, Paths: config.Paths{State: hubState}}
	wantSettings := config.History{KeepDays: 30, LimitBytes: 1_000_000_000}
	if err := hubLocal.SaveHistorySettings(t.Context(), wantSettings); err != nil {
		t.Fatalf("SaveHistorySettings: %v", err)
	}
	loaded, err := history.LoadSettings(hubState, config.History{})
	if err != nil || loaded != wantSettings {
		t.Fatalf("loaded=%+v err=%v, want %+v", loaded, err, wantSettings)
	}
	sum, err := hubLocal.HistorySummary(t.Context(), watch.Hub)
	if err != nil || sum.Count != 1 || sum.Unseen != 1 || sum.Settings != wantSettings {
		t.Fatalf("hub summary=%+v err=%v", sum, err)
	}
	cleared, err := hubLocal.ClearHistory(t.Context(), watch.Hub)
	if err != nil || cleared != 1 {
		t.Fatalf("ClearHistory hub: cleared=%d err=%v", cleared, err)
	}
	remaining, err := store.List()
	if err != nil || len(remaining) != 1 || remaining[0].Name != "queued-job" {
		t.Fatalf("remaining jobs=%+v err=%v", remaining, err)
	}
	counts, err := store.ModelCounts(remaining)
	if err != nil || len(counts) != 1 || counts[0].Good != 1 {
		t.Fatalf("model counts were not preserved after clear: %+v err=%v", counts, err)
	}

	// Worker real persistence + ClearHistory clears worker-history.json.
	workerState := t.TempDir()
	ws, err := history.OpenWorker(workerState)
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.Record(history.WorkerJob{Name: "w-job", Kind: "review", Model: "m", DurationMS: 5000, Outcome: history.OutcomeEnded})
	workerLocal := Local{Paths: config.Paths{State: workerState}}
	wSum, err := workerLocal.HistorySummary(t.Context(), watch.Worker)
	if err != nil || wSum.Count != 1 || wSum.Bytes <= 0 {
		t.Fatalf("worker summary=%+v err=%v", wSum, err)
	}
	wCleared, err := workerLocal.ClearHistory(t.Context(), watch.Worker)
	if err != nil || wCleared != 1 {
		t.Fatalf("ClearHistory worker: cleared=%d err=%v", wCleared, err)
	}
	wList, err := ws.List()
	if err != nil || len(wList) != 0 {
		t.Fatalf("worker history not cleared: %+v err=%v", wList, err)
	}
}

func TestWorkerOverviewGroupsLocalHistoryAndHostileText(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	ws, err := history.OpenWorker(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	ws.Now = func() time.Time { return now }
	_ = ws.Record(history.WorkerJob{
		Name: "auth-fix", Kind: "review", Model: "qwen-14b",
		Started: now.Add(-15 * time.Minute), Ended: now.Add(-10 * time.Minute),
		DurationMS: 300_000, Outcome: history.OutcomeEnded,
	})
	_ = ws.Record(history.WorkerJob{
		Name: "aborted-job", Kind: "task", Model: "qwen-14b",
		Started: now.Add(-3 * time.Minute), Ended: now.Add(-2 * time.Minute),
		DurationMS: 60_000, Outcome: history.OutcomeInterrupted,
	})

	local := Local{Paths: config.Paths{State: stateDir}}
	details := local.WorkerDetails(t.Context())
	if len(details.WorkerHistory) != 2 || details.WorkerHistory[0].Name != "aborted-job" {
		t.Fatalf("unexpected loaded worker history: %+v", details.WorkerHistory)
	}

	st := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role:     watch.Worker,
			Running:  true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "qwen-14b", State: llm.Available}},
		},
		Details: details,
	}
	lines := Render(st, 80, 24)
	assertLinesFit(t, lines, 80, 24, false)
	assertLinesFit(t, Render(st, 40, 20), 40, 20, false)
	plain := strings.Join(lines, "\n")
	for _, want := range []string{"Now", "+ available", "Next", "The hub decides", "Done", "aborted-job", "interrupted", "auth-fix", "ended"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in worker overview:\n%s", want, plain)
		}
	}

	// Hostile names in Now, Next, Done, and worker history must never leak control/BiDi runes.
	evil := "\x1b[31m\x1b]52;c;YQ==\x07\r\u202eevil\u2028name"
	st.Details.WorkerHistory = []history.WorkerJob{{
		Name: evil, Kind: evil, Model: evil, Ended: now.Add(-time.Minute), DurationMS: 1000, Outcome: evil,
	}}
	assertLinesFit(t, Render(st, 80, 24), 80, 24, false)
	assertLinesFit(t, Render(st, 40, 20), 40, 20, true)

	hubEvil := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role:     watch.Hub,
			Running:  true,
			Machines: []watch.Machine{{Name: evil, Model: evil, State: llm.Working, Jobs: []watch.Running{{Name: evil, Since: now}}}},
			Jobs: []queue.Job{
				{Name: evil, Kind: evil, Phase: queue.Waiting},
				{Name: "p-" + evil, Kind: evil, Phase: queue.Waiting, PausedBy: evil, Wanted: evil},
				{Name: "n-" + evil, Kind: evil, Phase: queue.Waiting, Wanted: "missing-" + evil},
				{Name: "d-" + evil, Kind: evil, Phase: queue.Failed, Ended: now.Add(-time.Hour), Reason: evil},
			},
			Models: []queue.Count{{Model: evil, Jobs: 1, Real: 1}},
		},
	}
	for _, v := range []View{ViewMain, ViewMachines, ViewHistory} {
		hubEvil.View = v
		assertLinesFit(t, Render(hubEvil, 80, 24), 80, 24, false)
		assertLinesFit(t, Render(hubEvil, 40, 20), 40, 20, true)
	}
}
