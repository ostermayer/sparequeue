package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type spyAllControllers struct {
	mutated     bool
	refusedName string
	pauseCalls  int
}

func (s *spyAllControllers) Snapshot(context.Context) (watch.Snapshot, error) {
	return watch.Snapshot{}, nil
}
func (s *spyAllControllers) Mark(string, string, queue.Verdict) error { s.mutated = true; return nil }
func (s *spyAllControllers) MarkText(string, queue.Verdict) error     { s.mutated = true; return nil }
func (s *spyAllControllers) MarkTextSession(string, int, queue.Verdict) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) StopWorker(context.Context) error { s.mutated = true; return nil }
func (s *spyAllControllers) WorkerDetails(context.Context) WorkerDetails {
	return WorkerDetails{}
}
func (s *spyAllControllers) JoinPool(context.Context, string, bool) (pool.JoinResult, error) {
	s.mutated = true
	return pool.JoinResult{}, nil
}
func (s *spyAllControllers) LeavePool(context.Context) error { s.mutated = true; return nil }
func (s *spyAllControllers) CreateInvite(context.Context) (string, string, time.Time, error) {
	s.mutated = true
	return "tok", "127.0.0.1:7429", time.Now().Add(time.Minute), nil
}
func (s *spyAllControllers) SelectModel(context.Context, string) error { s.mutated = true; return nil }
func (s *spyAllControllers) SetAvailable(context.Context, bool) error  { s.mutated = true; return nil }
func (s *spyAllControllers) PauseWorker(context.Context, bool) error {
	s.mutated = true
	s.pauseCalls++
	return nil
}
func (s *spyAllControllers) SetPower(context.Context, PowerSettings) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) AnswerQuestion(context.Context, string, string) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) PendingWorkers(context.Context) (hub.PendingState, error) {
	return hub.PendingState{}, nil
}
func (s *spyAllControllers) AcceptWorker(context.Context, string, string) (pool.EnrolledWorker, error) {
	s.mutated = true
	return pool.EnrolledWorker{Name: "w1"}, nil
}
func (s *spyAllControllers) RefuseWorker(_ context.Context, name string) error {
	s.mutated = true
	s.refusedName = name
	return nil
}
func (s *spyAllControllers) PollJoin(context.Context) (string, *pool.Joined, error) {
	return "pending", nil, nil
}
func (s *spyAllControllers) InspectSetup(context.Context) setup.Plan {
	return setup.Plan{NeedsLlama: true}
}
func (s *spyAllControllers) StartServerSetup(context.Context) error { s.mutated = true; return nil }
func (s *spyAllControllers) StartModelSetup(context.Context, setup.Request) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) CancelSetup(context.Context) error { s.mutated = true; return nil }
func (s *spyAllControllers) HistorySummary(context.Context, watch.Role) (queue.HistorySummary, error) {
	return queue.HistorySummary{}, nil
}
func (s *spyAllControllers) SaveHistorySettings(context.Context, config.History) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) ClearHistory(context.Context, watch.Role) (int, error) {
	s.mutated = true
	return 0, nil
}
func (s *spyAllControllers) WouldPruneHistory(context.Context, watch.Role, config.History) (int, error) {
	return 0, nil
}
func (s *spyAllControllers) MoveMachine(context.Context, []string, string, int) ([]string, error) {
	s.mutated = true
	return nil, nil
}
func (s *spyAllControllers) RetryJob(context.Context, string, queue.RetryOptions) error {
	s.mutated = true
	return nil
}
func (s *spyAllControllers) SetJobWorker(context.Context, string, string) error {
	s.mutated = true
	return nil
}

func TestApproveViewBlocksLettersGuardsArrowAndConfirmsRefuse(t *testing.T) {
	pending := []pool.PendingSummary{
		{ID: "i1", Name: "gpu-1", Address: "10.0.0.1", TriesLeft: 3},
		{ID: "i2", Name: "gpu-2", Address: "10.0.0.2", TriesLeft: 3},
	}

	// 1. Pasting "v1-box" into hub ViewMain must refuse nothing.
	st := State{
		View:     ViewMain,
		Snapshot: watch.Snapshot{Role: watch.Hub},
		Pending:  pending,
	}
	spy := &spyAllControllers{}
	done := make(chan struct{})
	r := startInputReader(strings.NewReader("v1-box"), done, 10*time.Millisecond)
	for ev := range r.events {
		st.dispatchEvent(t.Context(), ev, spy, r, 25*time.Millisecond)
		if spy.refusedName != "" {
			t.Fatalf("pasting v1-box refused %q", spy.refusedName)
		}
		if len(r.events) == 0 {
			break
		}
	}
	close(done)
	if spy.refusedName != "" {
		t.Fatalf("pasting v1-box refused %q", spy.refusedName)
	}

	// 2. In ViewApprove: x, j, k via HandleApproveChar must do nothing.
	st = State{View: ViewApprove, Snapshot: watch.Snapshot{Role: watch.Hub}, Pending: pending}
	spy = &spyAllControllers{}
	for _, ch := range []rune{'j', 'k', 'x', 'J', 'K', 'X'} {
		st.HandleApproveChar(t.Context(), ch, spy)
	}
	if st.SelectedPending != 0 || spy.refusedName != "" || st.hasConfirm() {
		t.Fatalf("x/j/k acted in HandleApproveChar: sel=%d refused=%q confirm=%q", st.SelectedPending, spy.refusedName, st.ConfirmAction)
	}

	// 3. Arrow keys move only while code field is empty; j/k never move via dispatchEvent.
	done2 := make(chan struct{})
	r2 := startInputReader(strings.NewReader("j\x1b[B1\x1b[A"), done2, 10*time.Millisecond)
	ev := <-r2.events // 'j'
	st.dispatchEvent(t.Context(), ev, spy, r2, 10*time.Millisecond)
	if st.SelectedPending != 0 {
		t.Fatalf("'j' moved selection in ViewApprove: sel=%d", st.SelectedPending)
	}
	ev = <-r2.events // Arrow Down (empty code)
	st.dispatchEvent(t.Context(), ev, spy, r2, 10*time.Millisecond)
	if st.SelectedPending != 1 {
		t.Fatalf("Arrow Down with empty code did not move: sel=%d", st.SelectedPending)
	}
	ev = <-r2.events // '1'
	st.dispatchEvent(t.Context(), ev, spy, r2, 10*time.Millisecond)
	ev = <-r2.events // Arrow Up (non-empty code)
	st.dispatchEvent(t.Context(), ev, spy, r2, 10*time.Millisecond)
	close(done2)
	if st.SelectedPending != 1 {
		t.Fatalf("Arrow Up moved while code field was non-empty: sel=%d", st.SelectedPending)
	}

	// 4. 'x' with non-empty code does nothing.
	st.Handle(t.Context(), KeyAlwaysPause, spy)
	if st.hasConfirm() || spy.refusedName != "" {
		t.Fatalf("Refuse acted with non-empty code: confirm=%q refused=%q", st.ConfirmAction, spy.refusedName)
	}

	// 5. 'x' with empty code + trailing paste is drained and does nothing.
	st.ApproveInput = ""
	done3 := make(chan struct{})
	r3 := startInputReader(strings.NewReader("xextra"), done3, 10*time.Millisecond)
	ev = <-r3.events
	st.dispatchEvent(t.Context(), ev, spy, r3, 25*time.Millisecond)
	close(done3)
	if st.hasConfirm() || spy.refusedName != "" || st.Notice != "Extra text was ignored." {
		t.Fatalf("pasted x in ViewApprove was not drained: confirm=%q refused=%q notice=%q", st.ConfirmAction, spy.refusedName, st.Notice)
	}

	// 6. Lone 'x' with empty code opens "Refuse gpu-2?" with No as default (Enter cancels, 'y' refuses).
	st.Handle(t.Context(), KeyAlwaysPause, spy)
	if !st.hasConfirm() || !strings.Contains(st.confirmPrompt(), "Refuse gpu-2?") {
		t.Fatalf("expected Refuse gpu-2? confirm, got action=%q prompt=%q", st.ConfirmAction, st.confirmPrompt())
	}
	st.Handle(t.Context(), KeyEnter, spy)
	if spy.refusedName != "" || st.hasConfirm() {
		t.Fatalf("Enter should default to No on Refuse confirm: refused=%q confirm=%q", spy.refusedName, st.ConfirmAction)
	}
	st.Handle(t.Context(), KeyAlwaysPause, spy)
	st.Handle(t.Context(), KeyYes, spy)
	if spy.refusedName != "gpu-2" {
		t.Fatalf("lone y did not refuse gpu-2: refused=%q", spy.refusedName)
	}
}

func TestNeedsAloneKeyTableCoversAllMutatingKeysAndBatteryResume(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	findingsJob := queue.Job{
		Name: "j1", Phase: queue.Done,
		Sessions: []queue.Session{{Number: 1, Findings: []queue.Finding{{ID: "1.1"}}}},
	}
	textJob := queue.Job{
		Name: "j2", Phase: queue.Done,
		Sessions: []queue.Session{{Number: 1, Text: "answer"}},
	}
	failedJob := queue.Job{Name: "j3", Phase: queue.Failed, Tries: []queue.Try{{Worker: "w1"}}}
	waitingJob := queue.Job{Name: "j4", Phase: queue.Waiting}
	machines := []watch.Machine{{Name: "w1", State: llm.Ready}, {Name: "w2", State: llm.Ready}}
	pending := []pool.PendingSummary{{ID: "i1", Name: "w3", Address: "10.0.0.3", TriesLeft: 3}}

	scenarios := []struct {
		name  string
		build func() State
	}{
		{"hub-main", func() State {
			return State{View: ViewMain, Snapshot: watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{findingsJob}, Machines: machines}, Pending: pending}
		}},
		{"worker-main-running", func() State {
			return State{
				View: ViewMain, Now: now, Snapshot: watch.Snapshot{Role: watch.Worker, Running: true},
				Details: WorkerDetails{
					Pool:  PoolInfo{Joined: true},
					Power: PowerState{Question: &PowerQuestion{ID: "q1", Prompt: "Battery?", Deadline: now.Add(time.Minute)}},
				},
			}
		}},
		{"worker-main-setup-paused", func() State {
			return State{
				View: ViewMain, Now: now, Snapshot: watch.Snapshot{Role: watch.Worker, Running: false},
				Details: WorkerDetails{Paused: true, Pool: PoolInfo{Joined: true}, Setup: &setup.Progress{Active: true, Phase: "model"}},
			}
		}},
		{"job-findings", func() State {
			return State{View: ViewJob, OpenedJob: "j1", Snapshot: watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{findingsJob}, Machines: machines}}
		}},
		{"job-text", func() State {
			return State{View: ViewJob, OpenedJob: "j2", Snapshot: watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{textJob}, Machines: machines}}
		}},
		{"job-failed", func() State {
			return State{View: ViewJob, OpenedJob: "j3", Snapshot: watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{failedJob}, Machines: machines}}
		}},
		{"job-waiting", func() State {
			return State{View: ViewJob, OpenedJob: "j4", Snapshot: watch.Snapshot{Role: watch.Hub, Jobs: []queue.Job{waitingJob}, Machines: machines}}
		}},
		{"models", func() State {
			return State{View: ViewModels, Snapshot: watch.Snapshot{Role: watch.Worker}, Details: WorkerDetails{Models: []ModelChoice{{Name: "m1"}}}}
		}},
		{"power", func() State {
			return State{View: ViewPower, Snapshot: watch.Snapshot{Role: watch.Worker}, Details: WorkerDetails{Power: PowerState{Settings: DefaultPowerSettings()}}}
		}},
		{"machines", func() State {
			return State{View: ViewMachines, Snapshot: watch.Snapshot{Role: watch.Hub, Machines: append([]watch.Machine(nil), machines...)}}
		}},
		{"history-dirty", func() State {
			return State{View: ViewHistory, Snapshot: watch.Snapshot{Role: watch.Hub}, HistoryDirty: true}
		}},
		{"approve-empty", func() State {
			return State{View: ViewApprove, Snapshot: watch.Snapshot{Role: watch.Hub}, Pending: pending}
		}},
		{"join-draft", func() State {
			return State{View: ViewJoin, JoinDraft: &pool.Invite{Address: "127.0.0.1:7429"}, JoinDraftToken: "tok"}
		}},
	}

	for _, sc := range scenarios {
		for k := KeyUp; k <= KeyApprove; k++ {
			st := sc.build()
			spy := &spyAllControllers{}
			before := st.needsAloneKey(k)
			st.Handle(t.Context(), k, spy)
			if (spy.mutated || st.hasConfirm()) && !before {
				t.Errorf("scenario %s key %v mutated controller or opened confirm but needsAloneKey was false", sc.name, k)
			}
		}
	}

	// A paused worker on battery must not resume through a paste containing "p".
	st := State{
		View:     ViewMain,
		Snapshot: watch.Snapshot{Role: watch.Worker, Running: true},
		Details:  WorkerDetails{Paused: true, Power: PowerState{HasBattery: true, OnBattery: true, Percent: 50}},
	}
	spy := &spyAllControllers{}
	done := make(chan struct{})
	defer close(done)
	r := startInputReader(strings.NewReader("pextra"), done, 10*time.Millisecond)
	ev := <-r.events
	st.dispatchEvent(t.Context(), ev, spy, r, 25*time.Millisecond)
	if spy.pauseCalls != 0 || !st.Details.Paused {
		t.Fatalf("pasted 'p' resumed paused worker on battery: calls=%d paused=%v", spy.pauseCalls, st.Details.Paused)
	}
}
