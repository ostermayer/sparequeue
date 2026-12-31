package hub

import (
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
)

func reserveJob(t *testing.T, h *Hub, worker string) {
	t.Helper()
	c, err := h.Store.ClaimNextFor("m", worker, true)
	if err != nil || c == nil {
		t.Fatalf("claim: %v %v", c, err)
	}
	defer c.Close()
	if c.Log.State().Steps == 0 {
		if err := c.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "step"}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Pause(worker, "m", 1); err != nil {
		t.Fatal(err)
	}
}

func TestReconcilePreservesNewReservation(t *testing.T) {
	h := testHub(t, "job")
	b := routingBoard(h)
	reserveJob(t, h, "worker-1")
	b.setStatus("worker-1", llm.Status{State: llm.Inactive})
	h.Now = func() time.Time {
		reserveJob(t, h, "worker-2")
		return time.Now()
	}
	h.reconcilePauses(b, nil)
	if j := get(t, h, "job"); j.PausedBy != "worker-2" {
		t.Fatalf("cleared replacement: %+v", j)
	}
}

func TestConnectedPauseExpiresAfterThirtyMinutes(t *testing.T) {
	for _, model := range []string{"", "m"} {
		h := testHub(t)
		b := routingBoard(h)
		now := time.Now().UTC().Truncate(time.Second)
		h.Now = func() time.Time { return now }
		h.Store.Now = h.Now
		addWaitingTask(t, h.Store, "job", model)
		reserveJob(t, h, "worker-1")
		b.setStatus("worker-1", llm.Status{State: llm.Paused, Model: "m"})
		now = now.Add(30*time.Minute - time.Nanosecond)
		h.reconcilePauses(b, nil)
		if get(t, h, "job").PausedBy == "" {
			t.Fatal("released early")
		}
		now = now.Add(time.Nanosecond)
		h.reconcilePauses(b, nil)
		j := get(t, h, "job")
		if j.Phase != queue.Waiting || j.PausedBy != "" || j.Wanted != model || len(j.Sessions) != 1 {
			t.Fatalf("expired pause: %+v", j)
		}
	}
}
