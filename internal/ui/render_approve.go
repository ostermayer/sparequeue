package ui

import (
	"context"
	"fmt"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/watch"
)

const hubUnreachableNotice = "Can't reach the hub. Trying again."

func (s *State) refreshExtras(ctx context.Context, source Source) {
	if ctrl, ok := source.(Controller); ok {
		s.Details = ctrl.WorkerDetails(ctx)
	}
	if sl, ok := source.(HistorySettingsLoader); ok {
		if settings, serr := sl.LoadHistorySettings(ctx); serr != nil {
			s.HistoryErr = serr.Error()
		} else {
			s.HistoryErr = ""
			s.HistorySettings = settings
		}
	}
	ac, ok := source.(ApprovalController)
	if !ok {
		return
	}
	if s.Snapshot.Role == watch.Worker {
		s.pollWorkerApproval(ctx, ac)
		return
	}
	if st, err := ac.PendingWorkers(ctx); err == nil {
		s.Pending = st.Pending
		s.UsedAlerts = st.Alerts
		if len(s.Pending) > 0 {
			s.SelectedPending = clamp(s.SelectedPending, 0, len(s.Pending)-1)
		} else {
			s.SelectedPending = 0
		}
	}
}

func (s *State) pollWorkerApproval(ctx context.Context, ac ApprovalController) {
	if s.Details.Pool.Joined || s.Details.Pool.Pending == nil {
		s.PendingPollStart, s.PendingPollFailures, s.PendingPollStopped = time.Time{}, 0, ""
		return
	}
	key := pendingJoinKey(s.Details.Pool.Pending)
	if s.PendingPollStopped == key {
		return
	}
	if s.PendingPollStopped != "" {
		s.PendingPollStopped, s.PendingPollStart, s.LastJoinPoll, s.PendingPollFailures = "", time.Time{}, time.Time{}, 0
	}
	now := s.Now
	if now.IsZero() {
		now = time.Now()
	}
	if s.PendingPollStart.IsZero() {
		s.PendingPollStart = now
	}
	delay := 2 * time.Second
	if now.Sub(s.PendingPollStart) >= time.Minute {
		delay = 10 * time.Second
	}
	if !s.LastJoinPoll.IsZero() && now.Sub(s.LastJoinPoll) < delay {
		return
	}
	s.LastJoinPoll = now
	st, joined, err := ac.PollJoin(ctx)
	s.applyJoinPollResult(key, st, joined, err)
}

func renderApprove(state State, p palette, width, height int) []string {
	lines := []string{
		p.bold(text.Fit("Pending Join Requests", width)),
		p.dim(text.Fit("Type the 6-digit code shown on the worker computer. Enter alone leaves it waiting.", width)),
		"",
	}
	if len(state.Pending) == 0 {
		lines = append(lines, p.dim(text.Fit("No pending join requests.", width)))
		return clampLines(lines, height)
	}
	sel := clamp(state.SelectedPending, 0, len(state.Pending)-1)
	for i, pw := range state.Pending {
		cursor := "  "
		if i == sel {
			cursor = "> "
		}
		addr := text.Line(pw.Address)
		if addr == "" {
			addr = "unknown address"
		}
		row := fmt.Sprintf("%s%s from %s  (%d tries left)", cursor, text.Line(pw.Name), addr, pw.TriesLeft)
		if i == sel {
			lines = append(lines, p.selected(padClean(row, width)))
		} else {
			lines = append(lines, text.Fit(row, width))
		}
	}
	lines = append(lines, "", kvLine("Code", state.ApproveInput, width, p, state.ApproveInput != ""))
	lines = append(lines, "", p.dim(text.Fit("Type code + Enter approve  Enter alone leave waiting  x refuse  Esc back", width)))
	return clampLines(lines, height)
}

func (s *State) inTextField() bool {
	return (s.View == ViewJoin && s.JoinDraft == nil) || s.View == ViewModelInput || s.View == ViewApprove
}

type viewKey struct {
	view View
	key  Key
}

// aloneKeys lists every (view, key) that mutates state or triggers a controller action.
var aloneKeys = map[viewKey]bool{
	{ViewMain, KeyAvailable}:      true,
	{ViewMain, KeyPause}:          true,
	{ViewMain, KeySetup}:          true,
	{ViewMain, KeyContinue}:       true,
	{ViewMain, KeyAlways}:         true,
	{ViewMain, KeyAlwaysPause}:    true,
	{ViewMain, KeyStop}:           true,
	{ViewMain, KeyLeave}:          true,
	{ViewMain, KeyInvite}:         true,
	{ViewMain, KeyApprove}:        true,
	{ViewJob, KeyReal}:            true,
	{ViewJob, KeyWrong}:           true,
	{ViewJob, KeyGood}:            true,
	{ViewJob, KeyBad}:             true,
	{ViewJob, KeyTryAgain}:        true,
	{ViewJob, KeyAlwaysPause}:     true,
	{ViewJob, KeyModel}:           true,
	{ViewModels, KeyEnter}:        true,
	{ViewPower, KeyEnter}:         true,
	{ViewPower, KeyLeft}:          true,
	{ViewPower, KeyRight}:         true,
	{ViewMachines, KeySetup}:      true,
	{ViewMachines, KeyAlways}:     true,
	{ViewHistory, KeyEnter}:       true,
	{ViewHistory, KeyContinue}:    true,
	{ViewApprove, KeyAlwaysPause}: true,
	{ViewApprove, KeyEnter}:       true,
	{ViewJoin, KeyYes}:            true,
	{ViewJoin, KeyEnter}:          true,
}

// needsAloneKey reports whether key answers a question, saves a setting, or mutates state.
func (s *State) needsAloneKey(key Key) bool {
	if s.hasConfirm() {
		return key == KeyYes || key == KeyEnter
	}
	return aloneKeys[viewKey{s.View, key}]
}

// dispatchEvent routes one decoded event, enforcing quiet-window draining in one place.
func (s *State) dispatchEvent(ctx context.Context, ev inputEvent, source Source, reader *inputReader, quiet time.Duration) (quit, refresh bool) {
	if s.inTextField() {
		isCtrlC := ev.raw == 3 || ev.key == KeyCtrlC
		isEsc := ev.raw == 0x1b || ev.key == KeyEsc
		isEnter := ev.raw == '\r' || ev.raw == '\n' || ev.key == KeyEnter
		if isCtrlC {
			return true, false
		}
		if isEsc {
			res := reader.drainAll(quiet)
			if res.ctrlC {
				return true, false
			}
			quit, refresh = s.Handle(ctx, KeyEsc, source)
			if res.dropped {
				s.Notice = "Extra text was ignored."
			}
			return quit, refresh
		}
		if isEnter {
			// Drain any trailing paste after Enter; if text was dropped, say so and do not act on this Enter.
			res := reader.drainAll(quiet)
			if res.ctrlC {
				return true, false
			}
			if res.dropped {
				s.Notice = "Extra text was ignored. Press Enter again to continue, or Esc to cancel."
				return false, false
			}
			return s.Handle(ctx, KeyEnter, source)
		}
		switch s.View {
		case ViewJoin:
			if ev.raw != 0 {
				return s.HandleInviteChar(ctx, rune(ev.raw), source)
			}
			if ev.key == KeyBackspace {
				return s.Handle(ctx, ev.key, source)
			}
		case ViewModelInput:
			if ev.raw != 0 {
				return s.HandleModelInputChar(ctx, rune(ev.raw), source)
			}
			if ev.key == KeyBackspace {
				return s.Handle(ctx, ev.key, source)
			}
		case ViewApprove:
			if s.ApproveInput == "" && ev.key == KeyAlwaysPause {
				res := reader.drainAll(quiet)
				if res.ctrlC {
					return true, false
				}
				if res.dropped {
					s.Notice = "Extra text was ignored."
					return false, false
				}
				return s.Handle(ctx, KeyAlwaysPause, source)
			}
			if ev.raw != 0 {
				return s.HandleApproveChar(ctx, rune(ev.raw), source)
			}
			if ev.key != KeyNone {
				return s.Handle(ctx, ev.key, source)
			}
		}
		return false, false
	}
	if ev.key != KeyNone {
		if s.needsAloneKey(ev.key) {
			res := reader.drainAll(quiet)
			if res.ctrlC {
				return true, false
			}
			if res.dropped {
				s.Notice = "Extra text was ignored."
				return false, false
			}
		}
		return s.Handle(ctx, ev.key, source)
	}
	return false, false
}

func (s *State) handleJoinConfirm(ctx context.Context, key Key, source Source) (bool, bool) {
	if len(s.JoinPublicAddrs) > 0 && !s.JoinPublicOK {
		switch key {
		case KeyYes:
			s.JoinPublicOK = true
			s.Notice = ""
		case KeyNo, KeyEsc, KeyEnter:
			s.clearJoinDraft()
			s.View = ViewMain
			s.Notice = "Join cancelled."
		}
		return false, false
	}
	switch key {
	case KeyYes:
		token := s.JoinDraftToken
		allowPublic := len(s.JoinPublicAddrs) > 0 && s.JoinPublicOK
		s.clearJoinDraft()
		ctrl, ok := source.(Controller)
		if !ok {
			s.View = ViewMain
			s.Notice = "Joining is not supported here."
			return false, false
		}
		res, err := ctrl.JoinPool(ctx, token, allowPublic)
		if err != nil {
			s.View = ViewMain
			s.Notice = "Join failed: " + err.Error()
			return false, false
		}
		if res.Pending != nil {
			s.Details.Pool.Pending = res.Pending
			s.PendingPollStopped, s.LastJoinPoll, s.PendingPollStart = "", time.Time{}, time.Time{}
			s.View = ViewMain
			s.Notice = fmt.Sprintf("Type this code on your hub: %s", pool.FormatJoinCode(res.Pending.Code))
			return false, true
		}
		if res.Joined != nil {
			s.Details.Pool = PoolInfo{
				Joined:         true,
				HubAddress:     res.Joined.HubAddress,
				HubFingerprint: res.Joined.HubFingerprint,
				WorkerName:     res.Joined.WorkerName,
			}
			s.View = ViewMain
			s.Notice = fmt.Sprintf("Joined %s as %s. Jobs from this hub run on your local model.", res.Joined.HubAddress, res.Joined.WorkerName)
		}
		return false, true
	case KeyNo, KeyEsc, KeyEnter:
		s.clearJoinDraft()
		s.View = ViewMain
		s.Notice = "Join cancelled."
	}
	return false, false
}
