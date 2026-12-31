package ui

import (
	"bytes"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type frameSignalWriter struct{ ch chan struct{} }

func (w frameSignalWriter) Write(p []byte) (int, error) {
	select {
	case w.ch <- struct{}{}:
	default:
	}
	return len(p), nil
}

func waitOutContains(t *testing.T, buf *bytes.Buffer, mu *sync.Mutex, sub string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := strings.Contains(buf.String(), sub)
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	got := buf.String()
	mu.Unlock()
	t.Fatalf("timed out waiting for %q in output (%d bytes)", sub, len(got))
}

func TestPasteAnswersNoQuestionAndConfirmsNothing(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	sec, _, _ := pool.NewSecret()
	inv := pool.Invite{Address: "10.0.0.5:7429", Fingerprint: strings.Repeat("a", 64), Secret: sec}

	runPaste := func(t *testing.T, state State, ctrl *fakeController, payload string) State {
		t.Helper()
		done := make(chan struct{})
		defer close(done)
		r := startInputReader(strings.NewReader(payload), done, 10*time.Millisecond)
		ev := <-r.events
		state.dispatchEvent(t.Context(), ev, ctrl, r, 25*time.Millisecond)
		return state
	}

	// 1. Power question: pasted "d\nextra\n" must not answer.
	t.Run("power-question", func(t *testing.T) {
		ctrl := &fakeController{}
		st := State{
			Now:      now,
			Snapshot: watch.Snapshot{Role: watch.Worker, Running: true},
			Details: WorkerDetails{Power: PowerState{
				Question: &PowerQuestion{ID: "q1", Prompt: "On battery. Work anyway?", Deadline: now.Add(time.Minute)},
			}},
		}
		st = runPaste(t, st, ctrl, "d/some/path\n")
		if len(ctrl.answers) != 0 {
			t.Fatalf("paste answered power question with %v", ctrl.answers)
		}
		if !strings.Contains(st.Notice, "Extra text was ignored.") {
			t.Fatalf("missing ignored notice: %q", st.Notice)
		}
	})

	// 2. Confirmations (Stop, Leave, Inactive, Clear History): pasted "y extra\n" must not confirm.
	for _, tc := range []struct {
		name   string
		action string
	}{
		{"stop", "stop"},
		{"leave", "leave"},
		{"inactive", "inactive"},
		{"clear-history", "clear_history"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctrl := &fakeController{}
			st := State{
				Now:           now,
				Snapshot:      watch.Snapshot{Role: watch.Worker, Running: true},
				ConfirmAction: tc.action,
				ConfirmStop:   tc.action == "stop",
			}
			st = runPaste(t, st, ctrl, "y extra\n")
			if ctrl.stopped > 0 || ctrl.leftCount > 0 || len(ctrl.availCalls) > 0 {
				t.Fatalf("paste confirmed %s: stopped=%d left=%d avail=%v", tc.action, ctrl.stopped, ctrl.leftCount, ctrl.availCalls)
			}
			if !strings.Contains(st.Notice, "Extra text was ignored.") {
				t.Fatalf("missing ignored notice for %s: %q", tc.action, st.Notice)
			}
		})
	}

	// 3. Join confirmation: pasted "y extra\n" must not join.
	t.Run("join-confirm", func(t *testing.T) {
		ctrl := &fakeController{}
		st := State{
			Now:            now,
			View:           ViewJoin,
			JoinDraft:      &inv,
			JoinDraftToken: "tok",
		}
		st = runPaste(t, st, ctrl, "y extra\n")
		if ctrl.joinedToken != "" {
			t.Fatalf("paste confirmed join: %q", ctrl.joinedToken)
		}
		if !strings.Contains(st.Notice, "Extra text was ignored.") {
			t.Fatalf("missing ignored notice for join: %q", st.Notice)
		}
	})
}
