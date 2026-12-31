package ui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
	"github.com/ostermayer/sparequeue/internal/worker"
)

// ApprovalController is an optional interface for hub join approval and worker approval polling.
type ApprovalController interface {
	PendingWorkers(ctx context.Context) (hub.PendingState, error)
	AcceptWorker(ctx context.Context, name, code string) (pool.EnrolledWorker, error)
	RefuseWorker(ctx context.Context, name string) error
	PollJoin(ctx context.Context) (string, *pool.Joined, error)
}

func (l Local) PendingWorkers(ctx context.Context) (hub.PendingState, error) {
	st, err := hub.AskPending(ctx, l.Paths)
	if err == nil || !errors.Is(err, transport.ErrNotRunning) {
		return st, err
	}
	if l.Paths.State == "" {
		return hub.PendingState{}, nil
	}
	ps, err := pool.Open(l.Paths.State)
	if err != nil {
		return hub.PendingState{}, err
	}
	now := time.Now()
	p, err := ps.Pending(now)
	if err != nil {
		return hub.PendingState{}, err
	}
	a, err := ps.UsedAlerts(now)
	return hub.PendingState{Pending: p, Alerts: a}, err
}

func (l Local) AcceptWorker(ctx context.Context, name, code string) (pool.EnrolledWorker, error) {
	w, err := hub.AskAcceptWorker(ctx, l.Paths, name, code)
	if err == nil || !errors.Is(err, transport.ErrNotRunning) {
		return w, err
	}
	ps, err := pool.Open(l.Paths.State)
	if err != nil {
		return pool.EnrolledWorker{}, err
	}
	var reserved []string
	if l.Watch != nil && l.Watch.Config != nil && l.Watch.Config.Hub != nil {
		for _, m := range l.Watch.Config.Hub.Workers {
			reserved = append(reserved, m.Name)
		}
	}
	enrolled, _, err := ps.AcceptPending(name, code, reserved, time.Now())
	return enrolled, err
}

func (l Local) RefuseWorker(ctx context.Context, name string) error {
	err := hub.AskRefuseWorker(ctx, l.Paths, name)
	if err == nil || !errors.Is(err, transport.ErrNotRunning) {
		return err
	}
	ps, err := pool.Open(l.Paths.State)
	if err != nil {
		return err
	}
	ok, err := ps.RefusePending(name, time.Now())
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("no pending worker named %q", name)
	}
	return nil
}

func (l Local) PollJoin(ctx context.Context) (string, *pool.Joined, error) {
	var resp struct {
		Status string       `json:"status"`
		Joined *pool.Joined `json:"joined,omitempty"`
	}
	err := worker.Post(ctx, l.Paths, "/join/poll", nil, &resp)
	if err == nil {
		return resp.Status, resp.Joined, nil
	}
	if errors.Is(err, transport.ErrNotRunning) && l.Paths.State != "" {
		st, j, perr := pool.PollPending(ctx, l.Paths.State)
		if st == "approved" {
			return st, &j, nil
		}
		return st, nil, perr
	}
	msg := err.Error()
	if strings.Contains(msg, pool.ErrJoinRefused.Error()) {
		return "refused", nil, pool.ErrJoinRefused
	}
	if strings.Contains(msg, pool.ErrJoinUnknown.Error()) {
		return "unknown", nil, pool.ErrJoinUnknown
	}
	return "", nil, err
}

func (s *State) openApprove() bool {
	if len(s.Pending) == 0 {
		s.Notice = "No pending join requests."
		return false
	}
	s.View = ViewApprove
	s.SelectedPending = clamp(s.SelectedPending, 0, len(s.Pending)-1)
	s.ApproveInput = ""
	s.Notice = ""
	return false
}

// HandleApproveChar processes typed code characters while ViewApprove is active.
func (s *State) HandleApproveChar(ctx context.Context, r rune, source Source) (quit, refresh bool) {
	switch r {
	case 3:
		return true, false
	case 0x1b:
		s.View, s.ApproveInput, s.Notice = ViewMain, "", ""
		return false, false
	case '\r', '\n':
		return false, s.submitApprove(ctx, source)
	case 0x7f, 0x08:
		if len(s.ApproveInput) > 0 {
			s.ApproveInput = s.ApproveInput[:len(s.ApproveInput)-1]
		}
		return false, false
	default:
		if ((r >= '0' && r <= '9') || r == ' ' || r == '-') && len(s.ApproveInput) < 12 {
			s.ApproveInput += string(r)
		}
		return false, false
	}
}

func (s *State) handleApprove(ctx context.Context, key Key, source Source) (bool, bool) {
	switch key {
	case KeyEsc:
		s.View, s.ApproveInput, s.Notice = ViewMain, "", ""
	case KeyUp:
		if s.ApproveInput == "" && len(s.Pending) > 0 {
			s.SelectedPending = clamp(s.SelectedPending-1, 0, len(s.Pending)-1)
		}
	case KeyDown:
		if s.ApproveInput == "" && len(s.Pending) > 0 {
			s.SelectedPending = clamp(s.SelectedPending+1, 0, len(s.Pending)-1)
		}
	case KeyEnter:
		return false, s.submitApprove(ctx, source)
	case KeyBackspace:
		if len(s.ApproveInput) > 0 {
			s.ApproveInput = s.ApproveInput[:len(s.ApproveInput)-1]
		}
	case KeyAlwaysPause:
		if s.ApproveInput == "" && len(s.Pending) > 0 {
			target := s.Pending[clamp(s.SelectedPending, 0, len(s.Pending)-1)]
			s.ConfirmAction, s.ConfirmTarget, s.Notice = "refuse", target.Name, ""
		}
	}
	return false, false
}

func (s *State) submitApprove(ctx context.Context, source Source) bool {
	code := strings.TrimSpace(s.ApproveInput)
	s.ApproveInput = ""
	if code == "" {
		// Enter leaves it waiting.
		s.View = ViewMain
		s.Notice = "Left pending worker waiting."
		return false
	}
	if len(s.Pending) == 0 {
		s.View = ViewMain
		s.Notice = "No pending join requests."
		return false
	}
	ac, ok := source.(ApprovalController)
	if !ok {
		s.Notice = "Approval is not supported here."
		return false
	}
	target := s.Pending[clamp(s.SelectedPending, 0, len(s.Pending)-1)]
	w, err := ac.AcceptWorker(ctx, target.Name, code)
	if err != nil {
		s.Notice = text.Line(err.Error())
		return true
	}
	s.View = ViewMain
	s.Notice = fmt.Sprintf("Approved %s. It will see the code of the jobs it claims.", text.Line(w.Name))
	return true
}

func (s *State) refusePendingWorker(ctx context.Context, name string, source Source) bool {
	if name == "" {
		s.View = ViewMain
		return false
	}
	ac, ok := source.(ApprovalController)
	if !ok {
		s.Notice = "Refusal is not supported here."
		return false
	}
	if err := ac.RefuseWorker(ctx, name); err != nil {
		s.Notice = text.Line(err.Error())
		return true
	}
	s.ApproveInput = ""
	s.Notice = fmt.Sprintf("Refused %s.", text.Line(name))
	if len(s.Pending) <= 1 {
		s.View = ViewMain
	}
	return true
}

func (s *State) submitInvite(_ context.Context, _ Source) bool {
	token := strings.TrimSpace(s.InviteInput)
	s.InviteInput = ""
	if token == "" {
		s.Notice = "Paste an invite token first."
		return false
	}
	inv, err := pool.ParseInvite(token)
	if err != nil {
		s.Notice = "Paste the complete invite token."
		return false
	}
	// Never connect on Enter; show hub addresses, key, trust disclosure, and public warning first.
	s.JoinDraft = &inv
	s.JoinDraftToken = token
	_, s.JoinPublicAddrs = pool.InviteNeedsPublicConfirm(inv)
	s.JoinPublicOK = false
	s.Notice = ""
	return false
}

func pendingJoinKey(p *pool.PendingJoin) string {
	return p.HubFingerprint + "|" + p.WorkerName + "|" + p.Code + "|" + p.Created.Format(time.RFC3339Nano)
}

func (s *State) applyJoinPollResult(key, st string, joined *pool.Joined, err error) {
	switch st {
	case "approved":
		s.PendingPollFailures, s.PendingPollStopped = 0, ""
		if joined != nil {
			s.Details.Pool = PoolInfo{Joined: true, HubAddress: joined.HubAddress, HubFingerprint: joined.HubFingerprint, WorkerName: joined.WorkerName}
			s.Notice = fmt.Sprintf("Approved and joined %s as %s.", joined.HubAddress, joined.WorkerName)
		}
	case "pending":
		s.PendingPollFailures = 0
		if s.Notice == hubUnreachableNotice {
			s.Notice = ""
		}
	case "refused":
		s.PendingPollFailures, s.PendingPollStopped, s.Details.Pool.Pending = 0, "", nil
		s.Notice = "The hub refused this join request. Local join state removed."
	case "unknown":
		s.PendingPollFailures, s.PendingPollStopped = 0, key
		if err != nil {
			s.Notice = err.Error()
		}
	default:
		if err == nil {
			return
		}
		if errors.Is(err, pool.ErrNoPending) || errors.Is(err, pool.ErrPendingChanged) || errors.Is(err, os.ErrNotExist) {
			s.PendingPollFailures = 0
			s.Notice = err.Error()
			return
		}
		if s.PendingPollFailures++; s.PendingPollFailures == 3 {
			s.Notice = hubUnreachableNotice
		}
	}
}
