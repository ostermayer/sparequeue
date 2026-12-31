package queue

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestPinnedResumeSumsAllOtherSessionsThreeWorkers(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), New{Name: "one", Kind: task, Brief: []byte("go")}); err != nil {
		t.Fatal(err)
	}

	// Worker 1 (unpinned) completes 1 step / 100 tokens in session 1.
	c1, err := store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || c1 == nil {
		t.Fatalf("c1: %v %v", c1, err)
	}
	if err := c1.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "s1"}, Tokens: 100}}); err != nil {
		t.Fatal(err)
	}
	_ = c1.RecordProgress()
	c1.Close()

	// Worker 2 (unpinned, same model) cannot continue session 1 -> creates session 2 (1 step / 50 tokens).
	c2, err := store.ClaimNextFor("model-a", "worker-2", false)
	if err != nil || c2 == nil {
		t.Fatalf("c2: %v %v", c2, err)
	}
	if err := c2.Log.Append(session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "s2"}, Tokens: 50}}); err != nil {
		t.Fatal(err)
	}
	_ = c2.RecordProgress()
	c2.Close()

	// Worker 3 (pinned to model-a) resumes session 2; session 1 must be summed into PriorSteps and PriorTokens.
	c3, err := store.ClaimNextFor("model-a", "worker-3", true)
	if err != nil || c3 == nil {
		t.Fatalf("c3: %v %v", c3, err)
	}
	defer c3.Close()
	if c3.PriorSteps != 1 || c3.PriorTokens != 100 {
		t.Fatalf("PriorSteps=%d PriorTokens=%d, want 1, 100", c3.PriorSteps, c3.PriorTokens)
	}
}

func TestPauseZeroStepSlotCapNoEmptySessionAndClear(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	task, err := kind.Load("", "task")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"one", "two"} {
		if err := store.Add(t.Context(), New{Name: name, Kind: task, Brief: []byte("go")}); err != nil {
			t.Fatal(err)
		}
	}

	// Claim with zero events must leave no session file on disk and cannot reserve on Pause.
	c0, err := store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || c0 == nil {
		t.Fatalf("c0: %v %v", c0, err)
	}
	if err := c0.Pause("worker-1", "model-a", 1); err != nil {
		t.Fatal(err)
	}
	c0.Close()
	entries, _ := os.ReadDir(filepath.Join(store.folder, "one", "sessions"))
	if len(entries) != 0 {
		t.Fatalf("expected 0 session files after empty claim, got %d", len(entries))
	}
	if job, _ := store.Get("one"); job.Wanted != "" {
		t.Fatalf("0-step pause created reservation: wanted=%q", job.Wanted)
	}

	// 1-step pause reserves job "one" for (worker-1, model-a).
	step := session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, Content: "step"}, Tokens: 10}}
	c1, err := store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || c1 == nil {
		t.Fatal(err)
	}
	if err := c1.Log.Append(step); err != nil {
		t.Fatal(err)
	}
	if err := c1.Pause("worker-1", "model-a", 1); err != nil {
		t.Fatal(err)
	}
	c1.Close()

	// A 1-slot worker already holding 1 reservation cannot reserve a second job ("two").
	c2, err := store.claim("two", ClaimOptions{Model: "model-a", Worker: "worker-1"})
	if err != nil || c2 == nil {
		t.Fatalf("claim two: %v %v", c2, err)
	}
	lock2, err := store.lock("two")
	if err != nil {
		t.Fatal(err)
	}
	c2.lock = lock2
	if err := c2.Log.Append(step); err != nil {
		t.Fatal(err)
	}
	if err := c2.Pause("worker-1", "model-a", 1); err != nil {
		t.Fatal(err)
	}
	c2.Close()
	if job, _ := store.Get("two"); job.Wanted != "" {
		t.Fatalf("1-slot worker reserved a second job: wanted=%q", job.Wanted)
	}

	// Resuming "one" with progress ends the reservation.
	c3, err := store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || c3 == nil {
		t.Fatalf("resume one: %v %v", c3, err)
	}
	if err := c3.Log.Append(step); err != nil {
		t.Fatal(err)
	}
	if err := c3.RecordProgress(); err != nil {
		t.Fatal(err)
	}
	c3.Close()
	if job, _ := store.Get("one"); job.Wanted != "" {
		t.Fatalf("resume with progress kept reservation: wanted=%q", job.Wanted)
	}

	// Pause again, then SettleFor on failure must clear reservation.
	c4, err := store.ClaimNextFor("model-a", "worker-1", false)
	if err != nil || c4 == nil {
		t.Fatal(err)
	}
	if err := c4.Pause("worker-1", "model-a", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := c4.SettleOutcome(Outcome{Worker: "worker-1", Code: llm.ReasonModelCrashed, Detail: "boom", MaxRetries: 5, EligibleWorkers: 2}); err != nil {
		t.Fatal(err)
	}
	c4.Close()
	if job, _ := store.Get("one"); job.Wanted != "" {
		t.Fatalf("SettleFor on failure kept reservation: wanted=%q", job.Wanted)
	}
}
