package ui

import (
	"context"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
)

func activeQuestion(q *PowerQuestion, now time.Time) *PowerQuestion {
	if q == nil {
		return nil
	}
	if !q.Deadline.IsZero() && !now.IsZero() && !now.Before(q.Deadline) {
		return nil
	}
	return q
}

func (s *State) handleWorkerMain(ctx context.Context, key Key, source Source) (bool, bool) {
	ctrl, hasCtrl := source.(Controller)
	// When a power question is open, c / p / d / x answer it immediately.
	if q := activeQuestion(s.Details.Power.Question, s.Now); q != nil {
		switch key {
		case KeyContinue:
			return false, s.answerQuestion(ctx, ctrl, hasCtrl, q.ID, "continue")
		case KeyPause:
			return false, s.answerQuestion(ctx, ctrl, hasCtrl, q.ID, "pause")
		case KeyAlways:
			return false, s.answerQuestion(ctx, ctrl, hasCtrl, q.ID, "always-continue")
		case KeyAlwaysPause:
			return false, s.answerQuestion(ctx, ctrl, hasCtrl, q.ID, "always-pause")
		}
	}
	switch key {
	case KeyStop:
		if !s.Snapshot.Running {
			s.Notice = "Worker is not running."
			return false, false
		}
		s.ConfirmStop = true
		s.ConfirmAction = "stop"
		s.Notice = ""
	case KeyInvite:
		s.View = ViewJoin
		s.InviteInput = ""
		s.clearJoinDraft()
		s.Notice = ""
	case KeyLeave:
		if !s.Details.Pool.Joined && s.Details.Pool.Pending == nil {
			s.Notice = "Worker is not joined to a pool."
			return false, false
		}
		s.ConfirmAction = "leave"
		s.Notice = ""
	case KeyModel:
		s.View = ViewModels
		s.SelectedModel = 0
		s.Notice = ""
	case KeyPower:
		if s.Details.Power.Settings.OnBattery == "" {
			s.Details.Power.Settings = DefaultPowerSettings()
		}
		s.View = ViewPower
		s.SelectedPower = 0
		s.Notice = ""
	case KeyHistory:
		return false, s.openHistory(ctx, source)
	case KeySetup:
		return false, s.startWorkerSetup(ctx, source)
	case KeyContinue:
		if s.Details.Setup != nil && s.Details.Setup.Active {
			return false, s.cancelWorkerSetup(ctx, source)
		}
	case KeyUp:
		s.Scroll = clamp(s.Scroll-1, 0, max(len(s.Details.WorkerHistory)-1, 0))
	case KeyDown:
		s.Scroll = clamp(s.Scroll+1, 0, max(len(s.Details.WorkerHistory)-1, 0))
	case KeyPageUp:
		s.Scroll = clamp(s.Scroll-5, 0, max(len(s.Details.WorkerHistory)-1, 0))
	case KeyPageDown:
		s.Scroll = clamp(s.Scroll+5, 0, max(len(s.Details.WorkerHistory)-1, 0))
	case KeyAvailable:
		if !hasCtrl {
			s.Notice = "Availability control is not supported here."
			return false, false
		}
		if s.Snapshot.Running {
			if s.workerWorking() {
				s.ConfirmAction = "inactive"
				s.Notice = ""
				return false, false
			}
			if err := ctrl.SetAvailable(ctx, false); err != nil {
				s.Notice = "Inactive failed: " + err.Error()
				return false, false
			}
			s.Notice = "Worker is inactive."
			return false, true
		}
		if err := ctrl.SetAvailable(ctx, true); err != nil {
			s.Notice = "Available failed: " + err.Error()
			return false, false
		}
		s.Notice = "Worker is available."
		return false, true
	case KeyPause:
		if !hasCtrl {
			s.Notice = "Pause control is not supported here."
			return false, false
		}
		target := !s.Details.Paused
		if target && s.workerWorking() {
			s.ConfirmAction = "pause"
			s.Notice = ""
			return false, false
		}
		if err := ctrl.PauseWorker(ctx, target); err != nil {
			s.Notice = "Pause failed: " + err.Error()
			return false, false
		}
		s.Details.Paused = target
		if target {
			s.Notice = "Worker paused."
		} else {
			s.Notice = "Worker resumed."
		}
		return false, true
	}
	return false, false
}

func (s *State) answerQuestion(ctx context.Context, ctrl Controller, hasCtrl bool, id, choice string) bool {
	if !hasCtrl {
		s.Notice = "Power answers are not supported here."
		return false
	}
	if err := ctrl.AnswerQuestion(ctx, id, choice); err != nil {
		s.Notice = "Answer failed: " + err.Error()
		return false
	}
	s.Details.Power.Question = nil
	s.Notice = "Answered power question: " + choice + "."
	return true
}

// HandleInviteChar processes one typed or pasted character while ViewJoin is active.
func (s *State) HandleInviteChar(ctx context.Context, r rune, source Source) (quit, refresh bool) {
	switch r {
	case 3:
		return true, false
	case 0x1b:
		s.View = ViewMain
		s.InviteInput = ""
		s.Notice = "Join cancelled."
		return false, false
	case '\r', '\n':
		return false, s.submitInvite(ctx, source)
	case 0x7f, 0x08:
		if len(s.InviteInput) > 0 {
			s.InviteInput = s.InviteInput[:len(s.InviteInput)-1]
		}
		return false, false
	default:
		if r >= 0x20 && r <= 0x7e && len(s.InviteInput) < pool.MaxInviteBytes {
			s.InviteInput += string(r)
		}
		return false, false
	}
}

func (s *State) clearJoinDraft() {
	s.JoinDraft = nil
	s.JoinDraftToken = ""
	s.JoinPublicAddrs = nil
	s.JoinPublicOK = false
}

func (s *State) handlePower(ctx context.Context, key Key, source Source) (bool, bool) {
	if key == KeyEsc {
		s.View = ViewMain
		s.Notice = ""
		return false, false
	}
	switch key {
	case KeyUp:
		s.SelectedPower = clamp(s.SelectedPower-1, 0, 4)
	case KeyDown:
		s.SelectedPower = clamp(s.SelectedPower+1, 0, 4)
	case KeyEnter, KeyRight, KeyLeft:
		step := 1
		if key == KeyLeft {
			step = -1
		}
		next := stepPowerSetting(s.Details.Power.Settings, s.SelectedPower, step)
		s.Details.Power.Settings = next
		if ctrl, ok := source.(Controller); ok {
			if err := ctrl.SetPower(ctx, next); err != nil {
				s.Notice = "Power update failed: " + err.Error()
				return false, false
			}
		}
		s.Notice = "Power settings updated."
		return false, true
	}
	return false, false
}

func stepPowerSetting(cur PowerSettings, row, delta int) PowerSettings {
	if cur.OnBattery == "" {
		cur = DefaultPowerSettings()
	}
	cycle := func(val string, opts []string) string {
		idx := 0
		for i, o := range opts {
			if o == val {
				idx = i
				break
			}
		}
		return opts[(idx+delta+len(opts))%len(opts)]
	}
	switch row {
	case 0:
		cur.OnBattery = cycle(cur.OnBattery, []string{"ask", "pause", "continue"})
	case 1:
		cur.OnPower = cycle(cur.OnPower, []string{"resume", "ask", "wait"})
	case 2:
		cur.StartOnBattery = cycle(cur.StartOnBattery, []string{"ask", "no", "yes"})
	case 3:
		cur.MinBattery = clamp(cur.MinBattery+delta*5, 10, 100)
	case 4:
		cur.AskSeconds = clamp(cur.AskSeconds+delta*15, 15, 300)
	}
	return cur
}
