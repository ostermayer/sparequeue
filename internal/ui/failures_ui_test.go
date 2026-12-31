package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type fakeRetrySource struct {
	fakeSource
	retriedName string
	retriedOpts queue.RetryOptions
}

func (f *fakeRetrySource) RetryJob(_ context.Context, name string, opts queue.RetryOptions) error {
	f.retriedName = name
	f.retriedOpts = opts
	return nil
}

func TestFailedJobUIIncompleteFindingsRetryActionsAndAttentionBanner(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)

	failedWithFinding := queue.Job{
		Name:      "fail-findings",
		Kind:      "review",
		Phase:     queue.Failed,
		Ended:     now.Add(-2 * time.Minute),
		Reason:    "the answer was cut off",
		Diagnosis: "This job failed with cut off on two machines.",
		NextStep:  "Inspect sq show fail-findings and run sq retry.",
		Tries:     []queue.Try{{Code: llm.ReasonCutOff, Worker: "worker-1", Model: "m1", Steps: 2}},
		Sessions: []queue.Session{{
			Number: 1, Model: "m1",
			Findings: []queue.Finding{{ID: "1.1", Finding: session.Finding{Number: 1, Severity: session.High, Title: "Real bug", File: "a.go", Line: 5}}},
		}},
	}
	failedClean := queue.Job{
		Name:   "fail-empty",
		Kind:   "review",
		Phase:  queue.Failed,
		Ended:  now.Add(-time.Minute),
		Reason: "model crashed",
		Tries:  []queue.Try{{Code: llm.ReasonModelCrashed, Worker: "worker-2", Model: "m1", Steps: 1, Detail: "exit 1"}},
	}
	retrying := queue.Job{
		Name:        "retrying-job",
		Kind:        "review",
		Phase:       queue.Waiting,
		RetryStatus: "Trying again on worker-2 (2 of 3): the answer was cut off.",
	}
	pinned := queue.Job{
		Name:         "pinned-job",
		Kind:         "review",
		Phase:        queue.Waiting,
		PinnedWorker: "worker-2",
	}
	snap := watch.Snapshot{
		Role:    watch.Hub,
		Running: true,
		Jobs:    []queue.Job{retrying, pinned, failedWithFinding, failedClean},
		Attention: &watch.Attention{
			Problem:      true,
			UnseenFailed: 2,
			Summary:      "2 jobs failed.",
			NextStep:     "Open Details to inspect failed jobs.",
		},
	}

	// Main screen shows attention banner on top, RetryStatus, and "waits for worker-2".
	st := State{Now: now}
	st.Apply(snap)
	mainOut := strings.Join(Render(st, 90, 24), "\n")
	for _, want := range []string{"! 2 jobs failed.", "Trying again on worker-2 (2 of 3)", "waits for worker-2", "failed (1 finding, incomplete)"} {
		if !strings.Contains(mainOut, want) {
			t.Fatalf("main screen missing %q:\n%s", want, mainOut)
		}
	}

	// Failed job with findings marks findings "incomplete" and supports t (Try Again) and x (other machine).
	src := &fakeRetrySource{fakeSource: fakeSource{snap: snap}}
	st.View = ViewJob
	st.OpenedJob = "fail-findings"
	jobOut := strings.Join(Render(st, 90, 24), "\n")
	if !strings.Contains(jobOut, "Findings (1) — incomplete") || !strings.Contains(jobOut, "t Try Again") {
		t.Fatalf("failed job view missing incomplete marker or retry hint:\n%s", jobOut)
	}
	st.Handle(t.Context(), KeyAlwaysPause, src) // 'x' -> Try on Another Machine
	if src.retriedName != "fail-findings" || src.retriedOpts.ExcludeWorker != "worker-1" {
		t.Fatalf("Try on Another Machine got name=%q opts=%+v", src.retriedName, src.retriedOpts)
	}

	// Failed job with 0 findings must NEVER look like "0 findings".
	st.View = ViewJob
	st.OpenedJob = "fail-empty"
	emptyOut := strings.Join(Render(st, 90, 24), "\n")
	if strings.Contains(emptyOut, "0 findings") || !strings.Contains(emptyOut, "Incomplete — job failed") {
		t.Fatalf("failed empty review looks clean or missing incomplete notice:\n%s", emptyOut)
	}
	st.Handle(t.Context(), KeyTryAgain, src) // 't' -> Try Again
	if src.retriedName != "fail-empty" || src.retriedOpts.ExcludeWorker != "" {
		t.Fatalf("Try Again got name=%q opts=%+v", src.retriedName, src.retriedOpts)
	}
}
