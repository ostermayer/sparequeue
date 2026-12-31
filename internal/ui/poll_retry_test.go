package ui

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type transientPollSource struct {
	status string
	err    error
	calls  int
}

func (s *transientPollSource) PendingWorkers(context.Context) (hub.PendingState, error) {
	return hub.PendingState{}, nil
}
func (s *transientPollSource) AcceptWorker(context.Context, string, string) (pool.EnrolledWorker, error) {
	return pool.EnrolledWorker{}, nil
}
func (s *transientPollSource) RefuseWorker(context.Context, string) error { return nil }
func (s *transientPollSource) PollJoin(context.Context) (string, *pool.Joined, error) {
	s.calls++
	return s.status, nil, s.err
}

func TestUIPollWorkerApprovalRetriesAndNotifiesAfterThree(t *testing.T) {
	src := &transientPollSource{err: errors.New("dial tcp 127.0.0.1:7429: connect: connection refused")}
	now := time.Now()
	st := State{
		Snapshot: watch.Snapshot{Role: watch.Worker},
		Details: WorkerDetails{
			Pool: PoolInfo{Pending: &pool.PendingJoin{HubAddress: "127.0.0.1:7429", WorkerName: "w1", Code: "123456"}},
		},
		Now: now,
	}
	for i := 1; i <= 6; i++ {
		st.Now = now.Add(time.Duration(i*3) * time.Second)
		st.pollWorkerApproval(t.Context(), src)
		if st.Details.Pool.Pending == nil {
			t.Fatalf("UI dropped pending on failure %d", i)
		}
		if i < 3 && st.Notice != "" {
			t.Fatalf("UI notice too early at failure %d: %q", i, st.Notice)
		}
		if i == 3 && st.Notice != "Can't reach the hub. Trying again." {
			t.Fatalf("UI notice at failure 3 = %q", st.Notice)
		}
	}
	// Clear notice manually and verify 7th failure does not re-trigger it without a good answer.
	st.Notice = ""
	st.Now = now.Add(21 * time.Second)
	st.pollWorkerApproval(t.Context(), src)
	if st.Notice != "" {
		t.Fatalf("UI repeated unreachable notice without recovery: %q", st.Notice)
	}
	// Good answer ("pending") resets count.
	src.status, src.err = "pending", nil
	st.Now = now.Add(24 * time.Second)
	st.pollWorkerApproval(t.Context(), src)
	// Next 3 failures trigger notice again.
	src.status, src.err = "", errors.New("connection refused")
	for i := 1; i <= 3; i++ {
		st.Now = now.Add(time.Duration(24+i*3) * time.Second)
		st.pollWorkerApproval(t.Context(), src)
	}
	if st.Notice != "Can't reach the hub. Trying again." {
		t.Fatalf("UI notice after second outage = %q", st.Notice)
	}
}
