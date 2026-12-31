package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func TestWorkerWorkingJobSingleMissingStepAndQuestionDeadline80x24(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 10, 0, 0, time.UTC)
	st := State{
		Now: now,
		Snapshot: watch.Snapshot{
			Role: watch.Worker, Running: true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "qwen-14b", State: llm.Working}},
		},
		Details: WorkerDetails{
			Phase: "working",
			Jobs:  []watch.Running{{Name: "review-auth", Since: now.Add(-2*time.Minute - 15*time.Second)}},
			Pool:  PoolInfo{Joined: true, HubAddress: "10.0.0.5:7429", HubFingerprint: strings.Repeat("c", 64), WorkerName: "worker-1"},
			Power: PowerState{
				HasBattery: true, OnBattery: true, Percent: 72,
				Settings: DefaultPowerSettings(),
				Question: &PowerQuestion{ID: "q9", Prompt: "On battery (72%). Work anyway?", Deadline: now.Add(35 * time.Second)},
			},
			Missing: []string{"Install Bubblewrap. See docs/setup-linux.md.", "Put a GGUF file in models."},
		},
	}

	lines := Render(st, 80, 24)
	assertLinesFit(t, lines, 80, 24, false)
	assertLinesFit(t, Render(st, 80, 24), 80, 24, true)
	plain := strings.Join(lines, "\n")

	for _, want := range []string{
		"* working",
		"review-auth",
		"2m15s",
		"On battery (72%). Work anyway? (35s)",
		"always-pause",
		"Next Step",
		"Install Bubblewrap. See docs/setup-linux.md.",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("80x24 worker view missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "Put a GGUF file in models.") {
		t.Fatalf("expected only one missing step at a time:\n%s", plain)
	}

	// Expired question must be hidden and ignored.
	st.Now = now.Add(36 * time.Second)
	expired := strings.Join(Render(st, 80, 24), "\n")
	if strings.Contains(expired, "On battery (72%). Work anyway?") {
		t.Fatalf("expired power question still rendered:\n%s", expired)
	}
}

func TestWorkerDestructiveActionsRequireConfirmationAndQuestionChoices(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	ctrl := &fakeController{
		fakeSource: fakeSource{snap: watch.Snapshot{
			Role: watch.Worker, Running: true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "alpha-8b", State: llm.Working}},
		}},
		details: WorkerDetails{
			Phase: "working",
			Jobs:  []watch.Running{{Name: "job-1", Since: now.Add(-30 * time.Second)}},
			Pool:  PoolInfo{Joined: true, HubAddress: "10.0.0.5:7429", HubFingerprint: strings.Repeat("d", 64), WorkerName: "worker-1"},
			Power: PowerState{
				HasBattery: true, OnBattery: true, Percent: 60,
				Settings: DefaultPowerSettings(),
				Question: &PowerQuestion{ID: "q2", Prompt: "On battery (60%). Work anyway?", Deadline: now.Add(20 * time.Second)},
			},
			Models: []ModelChoice{
				{Name: "alpha-8b", SizeBytes: 5 << 30, Fits: true, Selected: true},
				{Name: "beta-14b", SizeBytes: 9 << 30, Fits: true, Selected: false},
			},
		},
	}
	st := State{Now: now, Snapshot: ctrl.snap, Details: ctrl.details}

	// Answer open power question with x (always-pause).
	st.Handle(t.Context(), KeyAlwaysPause, ctrl)
	if len(ctrl.answers) != 1 || ctrl.answers[0] != "q2:always-pause" {
		t.Fatalf("answers=%v", ctrl.answers)
	}

	// Pausing while working must ask first.
	st.Handle(t.Context(), KeyPause, ctrl)
	if !st.hasConfirm() || len(ctrl.pauseCalls) != 0 {
		t.Fatalf("pause during work did not ask confirmation")
	}
	if !strings.Contains(strings.Join(Render(st, 80, 24), "\n"), "Pause worker and stop current request?") {
		t.Fatalf("missing pause confirmation prompt")
	}
	st.Handle(t.Context(), KeyNo, ctrl)
	if st.hasConfirm() || len(ctrl.pauseCalls) != 0 {
		t.Fatalf("cancel pause failed")
	}
	st.Handle(t.Context(), KeyPause, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	if len(ctrl.pauseCalls) != 1 || !ctrl.pauseCalls[0] {
		t.Fatalf("confirmed pause did not run: %v", ctrl.pauseCalls)
	}

	// Switching models while running must ask first.
	st.Handle(t.Context(), KeyModel, ctrl)
	st.Handle(t.Context(), KeyDown, ctrl)
	st.Handle(t.Context(), KeyEnter, ctrl)
	if !st.hasConfirm() || ctrl.selectedMod != "" {
		t.Fatalf("model switch while running did not ask confirmation")
	}
	st.Handle(t.Context(), KeyYes, ctrl)
	if ctrl.selectedMod != "beta-14b" || st.View != ViewMain {
		t.Fatalf("confirmed model switch failed: %q view=%v", ctrl.selectedMod, st.View)
	}

	// Going inactive while running must ask first.
	st.Handle(t.Context(), KeyAvailable, ctrl)
	if !st.hasConfirm() || len(ctrl.availCalls) != 0 {
		t.Fatalf("inactive did not ask confirmation")
	}
	st.Handle(t.Context(), KeyEsc, ctrl)
	if st.hasConfirm() || len(ctrl.availCalls) != 0 {
		t.Fatalf("esc did not cancel inactive")
	}
	st.Handle(t.Context(), KeyAvailable, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	if len(ctrl.availCalls) != 1 || ctrl.availCalls[0] {
		t.Fatalf("confirmed inactive failed: %v", ctrl.availCalls)
	}

	// Leaving pool must ask first.
	st.Handle(t.Context(), KeyLeave, ctrl)
	if !st.hasConfirm() || ctrl.leftCount != 0 {
		t.Fatalf("leave did not ask confirmation")
	}
	if !strings.Contains(strings.Join(Render(st, 80, 24), "\n"), "Leave this pool") {
		t.Fatalf("missing leave confirmation prompt")
	}
	st.Handle(t.Context(), KeyNo, ctrl)
	if st.hasConfirm() || ctrl.leftCount != 0 {
		t.Fatalf("cancel leave failed")
	}
	st.Handle(t.Context(), KeyLeave, ctrl)
	st.Handle(t.Context(), KeyYes, ctrl)
	if ctrl.leftCount != 1 || st.Details.Pool.Joined {
		t.Fatalf("confirmed leave failed: count=%d joined=%t", ctrl.leftCount, st.Details.Pool.Joined)
	}

	// With no job running (available/idle), 'a' to go inactive and model switch act at once without asking.
	idleCtrl := &fakeController{
		fakeSource: fakeSource{snap: watch.Snapshot{
			Role: watch.Worker, Running: true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "alpha-8b", State: llm.Available}},
		}},
		details: WorkerDetails{
			Phase: "available",
			Models: []ModelChoice{
				{Name: "alpha-8b", SizeBytes: 5 << 30, Fits: true, Selected: true},
				{Name: "beta-14b", SizeBytes: 9 << 30, Fits: true, Selected: false},
			},
		},
	}
	idleSt := State{Now: now, Snapshot: idleCtrl.snap, Details: idleCtrl.details}
	idleSt.Handle(t.Context(), KeyModel, idleCtrl)
	idleSt.Handle(t.Context(), KeyDown, idleCtrl)
	idleSt.Handle(t.Context(), KeyEnter, idleCtrl)
	if idleSt.hasConfirm() || idleCtrl.selectedMod != "beta-14b" {
		t.Fatalf("idle model switch asked or failed: confirm=%t model=%q", idleSt.hasConfirm(), idleCtrl.selectedMod)
	}
	idleSt.Handle(t.Context(), KeyAvailable, idleCtrl)
	if idleSt.hasConfirm() || len(idleCtrl.availCalls) != 1 || idleCtrl.availCalls[0] {
		t.Fatalf("idle inactive asked or failed: confirm=%t avail=%v", idleSt.hasConfirm(), idleCtrl.availCalls)
	}
}
