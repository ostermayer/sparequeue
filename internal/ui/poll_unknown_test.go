package ui

import (
	"context"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type unknownPollController struct {
	polls int
}

func (u *unknownPollController) Snapshot(context.Context) (watch.Snapshot, error) {
	return watch.Snapshot{Role: watch.Worker}, nil
}
func (u *unknownPollController) PendingWorkers(context.Context) (hub.PendingState, error) {
	return hub.PendingState{}, nil
}
func (u *unknownPollController) AcceptWorker(context.Context, string, string) (pool.EnrolledWorker, error) {
	return pool.EnrolledWorker{}, nil
}
func (u *unknownPollController) RefuseWorker(context.Context, string) error { return nil }
func (u *unknownPollController) PollJoin(context.Context) (string, *pool.Joined, error) {
	u.polls++
	return "unknown", nil, pool.ErrJoinUnknown
}

func TestUIPollStopsOnUnknownShowsReasonOnceAndKeepsPending(t *testing.T) {
	ctrl := &unknownPollController{}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	pend := &pool.PendingJoin{
		HubAddress:     "127.0.0.1:7429",
		HubFingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		WorkerName:     "w1",
		Code:           "123456",
		Created:        now,
	}
	st := State{
		Now:      now,
		Snapshot: watch.Snapshot{Role: watch.Worker},
		Details:  WorkerDetails{Pool: PoolInfo{Pending: pend}},
	}
	st.pollWorkerApproval(t.Context(), ctrl)
	if ctrl.polls != 1 {
		t.Fatalf("first poll count = %d, want 1", ctrl.polls)
	}
	if st.Notice != pool.ErrJoinUnknown.Error() {
		t.Fatalf("notice = %q, want %q", st.Notice, pool.ErrJoinUnknown.Error())
	}
	if st.Details.Pool.Pending == nil {
		t.Fatal("pending join was cleared on unknown answer")
	}

	// Clear notice and advance time well past the poll interval; UI must not poll again or re-show notice.
	st.Notice = ""
	st.Now = now.Add(30 * time.Second)
	st.pollWorkerApproval(t.Context(), ctrl)
	if ctrl.polls != 1 {
		t.Fatalf("poll continued after unknown: count = %d, want 1", ctrl.polls)
	}
	if st.Notice != "" {
		t.Fatalf("notice re-shown after unknown: %q", st.Notice)
	}
	if st.Details.Pool.Pending == nil {
		t.Fatal("pending join disappeared after unknown")
	}

	// A new pending join (different code/timestamp) resumes polling.
	st.Details.Pool.Pending = &pool.PendingJoin{
		HubAddress:     pend.HubAddress,
		HubFingerprint: pend.HubFingerprint,
		WorkerName:     "w1",
		Code:           "654321",
		Created:        now.Add(time.Minute),
	}
	st.Now = now.Add(time.Minute)
	st.pollWorkerApproval(t.Context(), ctrl)
	if ctrl.polls != 2 {
		t.Fatalf("new pending join did not resume polling: count = %d, want 2", ctrl.polls)
	}
}
