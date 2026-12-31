package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestHubOverviewGroupsBadgesOrderAnd80x24(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	st := State{
		Now:             now,
		HistorySettings: config.History{KeepDays: 7},
		Snapshot: watch.Snapshot{
			Role:    watch.Hub,
			Running: true,
			Machines: []watch.Machine{
				{Name: "worker-1", Model: "model-alpha", State: llm.Working, Jobs: []watch.Running{
					{Name: "run-job", Since: now.Add(-4*time.Minute - 10*time.Second)},
				}},
				{Name: "worker-2", Model: "model-offline", State: llm.Gone},
			},
			Jobs: []queue.Job{
				{
					Name: "run-job", Kind: "review", Phase: queue.Waiting, Added: now.Add(-10 * time.Minute),
					Sessions: []queue.Session{{Number: 1, Model: "model-alpha", Findings: []queue.Finding{{ID: "1.1"}, {ID: "1.2"}}}},
				},
				{Name: "paused-job", Kind: "review", Phase: queue.Waiting, PausedBy: "worker-3", Wanted: "model-gamma", Added: now.Add(-9 * time.Minute)},
				{Name: "next-first", Kind: "review", Phase: queue.Waiting, Added: now.Add(-8 * time.Minute)},
				{Name: "next-blocked", Kind: "review", Phase: queue.Waiting, Wanted: "model-offline", Added: now.Add(-7 * time.Minute)},
				{
					Name: "done-older", Kind: "review", Phase: queue.Done,
					Ended: now.Add(-6*24*time.Hour - 2*time.Hour), Seen: false,
					Sessions: []queue.Session{{Number: 1, Model: "model-alpha", Ended: true, Findings: []queue.Finding{
						{ID: "1.1", Verdict: queue.Real}, {ID: "1.2", Verdict: queue.Wrong}, {ID: "1.3", Verdict: queue.Unchecked},
					}}},
				},
				{
					Name: "done-newest", Kind: "task", Phase: queue.Done,
					Ended: now.Add(-2 * time.Minute), Seen: false,
					Sessions: []queue.Session{{Number: 1, Model: "model-alpha", Ended: true, Text: "ok", Verdict: queue.Good}},
				},
				{Name: "done-failed", Kind: "review", Phase: queue.Failed, Ended: now.Add(-3 * time.Hour), Seen: true, Reason: "token limit"},
			},
		},
	}

	lines := Render(st, 80, 24)
	assertLinesFit(t, lines, 80, 24, false)
	assertLinesFit(t, Render(State{Now: now, Color: true, HistorySettings: st.HistorySettings, Snapshot: st.Snapshot}, 80, 24), 80, 24, true)
	plain := strings.Join(lines, "\n")

	for _, want := range []string{
		"Now", "run-job", "worker-1", "model-alpha", "4m10s", "2 findings",
		"paused-job", "paused by worker-3 (model-gamma)",
		"Next", "next-first", "next-blocked", "waits for model model-offline",
		"Done", "done-newest", "answer [G]", "2m", "new",
		"done-failed", "failed: token limit", "3h",
		"done-older", "3 findings (1R 1W 1U)", "6d", "clears tomorrow",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in hub overview:\n%s", want, plain)
		}
	}
	// Verify order: Now before Next before Done, and Done newest first.
	nowIdx, nextIdx, doneIdx := strings.Index(plain, "\nNow"), strings.Index(plain, "\nNext"), strings.Index(plain, "\nDone")
	if !(nowIdx > 0 && nextIdx > nowIdx && doneIdx > nextIdx) {
		t.Fatalf("groups out of order: now=%d next=%d done=%d\n%s", nowIdx, nextIdx, doneIdx, plain)
	}
	if strings.Index(plain, "done-newest") > strings.Index(plain, "done-failed") ||
		strings.Index(plain, "done-failed") > strings.Index(plain, "done-older") {
		t.Fatalf("Done jobs are not newest ended first:\n%s", plain)
	}
	if strings.Index(plain, "next-first") > strings.Index(plain, "next-blocked") {
		t.Fatalf("Next jobs are not in run order:\n%s", plain)
	}
}

func TestHubEmptyGroupsAndMachinesDetailsView(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	st := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role:    watch.Hub,
			Running: true,
			Machines: []watch.Machine{
				{Name: "worker-1", Model: "qwen-14b", State: llm.Ready},
				{Name: "worker-2", Model: "llama-8b", State: llm.Asleep},
			},
			Models: []queue.Count{{Model: "qwen-14b", Jobs: 4, Real: 3, Wrong: 1}},
		},
	}
	plain := strings.Join(Render(st, 80, 24), "\n")
	for _, want := range []string{
		`No active work. Run sq review "Check ..." or sq ask "..."`,
		`Nothing queued. Run sq review "Check ..." or sq ask "..."`,
		"No finished work yet.",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing empty hint %q:\n%s", want, plain)
		}
	}

	// Key 'w' opens Machines & Models details view, Esc returns.
	src := &fakeSource{snap: st.Snapshot}
	st.Handle(t.Context(), KeyWrong, src)
	if st.View != ViewMachines {
		t.Fatalf("view=%v, want ViewMachines", st.View)
	}
	mLines := Render(st, 80, 24)
	assertLinesFit(t, mLines, 80, 24, false)
	mPlain := strings.Join(mLines, "\n")
	for _, want := range []string{"Machines", "worker-1", "worker-2", "Models", "qwen-14b", "3R 1W"} {
		if !strings.Contains(mPlain, want) {
			t.Fatalf("missing %q in ViewMachines:\n%s", want, mPlain)
		}
	}
	st.Handle(t.Context(), KeyEsc, src)
	if st.View != ViewMain {
		t.Fatalf("expected Esc to return to ViewMain, got %v", st.View)
	}
}

func TestHubEnterMarksSeenAndClearsNewBadge(t *testing.T) {
	store, err := queue.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), queue.New{Name: "alpha-task", Kind: task, Brief: []byte("check")}); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimNext("model-a")
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	_ = claim.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{
		Role: llm.Assistant, ToolCalls: []llm.ToolCall{{ID: "1", Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}},
	}, Tokens: 1}})
	_ = claim.Log.Append(session.Event{Result: &session.Result{CallID: "1", Text: "ok", Finish: &session.Finish{Text: "done"}}})
	_ = claim.Log.Append(session.Event{End: &session.End{}})
	_, _ = claim.SettleOutcome(queue.Outcome{MaxRetries: 3})
	_ = claim.Close()

	job, err := store.Get("alpha-task")
	if err != nil || job.Seen {
		t.Fatalf("expected unseen ended job, got seen=%t err=%v", job.Seen, err)
	}

	local := Local{Store: store}
	st := State{
		Now:      time.Now(),
		Snapshot: watch.Snapshot{Role: watch.Hub, Running: true, Jobs: []queue.Job{job}},
	}
	if !strings.Contains(strings.Join(Render(st, 80, 24), "\n"), "new") {
		t.Fatalf("expected new badge before Enter")
	}
	_, refresh := st.Handle(t.Context(), KeyEnter, local)
	if !refresh || st.View != ViewJob || st.OpenedJob != "alpha-task" {
		t.Fatalf("unexpected enter result: refresh=%t view=%v opened=%q", refresh, st.View, st.OpenedJob)
	}
	updated, err := store.Get("alpha-task")
	if err != nil || !updated.Seen {
		t.Fatalf("expected store job marked seen, got seen=%t err=%v", updated.Seen, err)
	}
	st.Handle(t.Context(), KeyEsc, local)
	after := strings.Join(Render(st, 80, 24), "\n")
	if strings.Contains(after, " new") {
		t.Fatalf("new badge remained after Enter:\n%s", after)
	}
}

func TestHub1000Jobs80x24FastAndCountsHidden(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	jobs := make([]queue.Job, 0, 1000)
	var running []watch.Running
	for i := range 5 {
		name := fmt.Sprintf("now-%04d", i)
		jobs = append(jobs, queue.Job{Name: name, Kind: "review", Phase: queue.Waiting, Added: now.Add(-time.Hour)})
		running = append(running, watch.Running{Name: name, Since: now.Add(-time.Minute)})
	}
	for i := range 15 {
		jobs = append(jobs, queue.Job{Name: fmt.Sprintf("next-%04d", i), Kind: "review", Phase: queue.Waiting, Added: now.Add(time.Duration(i) * time.Second)})
	}
	for i := range 980 {
		jobs = append(jobs, queue.Job{
			Name:  fmt.Sprintf("done-%04d", i),
			Kind:  "task",
			Phase: queue.Done,
			Ended: now.Add(-time.Duration(i+1) * time.Minute),
			Seen:  i%2 == 0,
		})
	}
	st := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role:     watch.Hub,
			Running:  true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "m", State: llm.Working, Jobs: running}},
			Jobs:     jobs,
		},
	}

	start := time.Now()
	lines := Render(st, 80, 24)
	elapsed := time.Since(start)
	assertLinesFit(t, lines, 80, 24, false)
	if elapsed > 200*time.Millisecond {
		t.Fatalf("rendering 1000 jobs took %v, want < 200ms", elapsed)
	}
	plain := strings.Join(lines, "\n")
	for _, want := range []string{"Now", "Next", "Done", "(+"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in 1000-job 80x24 render:\n%s", want, plain)
		}
	}
}
