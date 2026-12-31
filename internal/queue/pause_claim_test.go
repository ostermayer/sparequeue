package queue

import (
	"testing"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestPausedJobBelongsToWorkerUnlessModelPinned(t *testing.T) {
	s := testStore(t, "job")
	c1, err := s.ClaimNextFor("m", "w1", false)
	if err != nil || c1 == nil {
		t.Fatalf("claim w1: %v %v", c1, err)
	}
	step := session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "step"}, Tokens: 10}}
	if err := c1.Log.Append(step); err != nil {
		t.Fatal(err)
	}
	if err := c1.Pause("w1", "m", 1); err != nil {
		t.Fatal(err)
	}
	c1.Close()

	// Another worker without ModelPinned must NOT claim w1's paused job.
	if cOther, err := s.ClaimNextFor("m", "w2", false); err != nil || cOther != nil {
		if cOther != nil {
			cOther.Close()
		}
		t.Fatalf("unpinned w2 claimed w1's paused job: %v err=%v", cOther, err)
	}

	// w1 itself can reclaim its own paused job even without ModelPinned.
	cSelf, err := s.ClaimNextFor("m", "w1", false)
	if err != nil || cSelf == nil || cSelf.SessionNumber != 1 {
		if cSelf != nil {
			cSelf.Close()
		}
		t.Fatalf("w1 could not reclaim its own paused job: %v err=%v", cSelf, err)
	}
	if err := cSelf.Pause("w1", "m", 1); err != nil {
		t.Fatal(err)
	}
	cSelf.Close()

	// Another worker WITH ModelPinned CAN take it and resume session 1.
	cPinned, err := s.ClaimNextFor("m", "w2", true)
	if err != nil || cPinned == nil || cPinned.SessionNumber != 1 {
		if cPinned != nil {
			cPinned.Close()
		}
		t.Fatalf("model-pinned w2 could not resume paused job: %v err=%v", cPinned, err)
	}
	cPinned.Close()
}
