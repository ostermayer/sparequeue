package queue

import (
	"errors"
	"os"
	"testing"

	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestSavedFinishNeedsNoWorker(t *testing.T) {
	store := testStore(t)
	task, _ := kind.Load("", "task")
	if err := store.Add(t.Context(), New{Name: "reply", Kind: task, Brief: []byte("b"), Model: "m"}); err != nil {
		t.Fatal(err)
	}
	c := take(t, store, "m")
	for _, e := range finishWith("saved")[:2] {
		if err := c.Log.Append(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.Recover(); err != nil {
			t.Fatal(err)
		}
	}
	j, err := store.Get("reply")
	if err != nil || j.Phase != Done || len(j.Sessions) != 1 || !j.Sessions[0].Ended {
		t.Fatalf("%+v %v", j, err)
	}
	if data, err := os.ReadFile(store.path("reply", "result.txt")); err != nil || string(data) != "saved\n" {
		t.Fatalf("%q %v", data, err)
	}
}

func TestResumedModelEndsTheWholeRun(t *testing.T) {
	store := testStore(t, "job")
	for _, m := range []string{"a", "b"} {
		c := take(t, store, m)
		report(t, c)
		_, serr := c.SettleOutcome(Outcome{Code: llm.ReasonWorkerLost, Detail: "lost", MaxRetries: 3})
		if err := errors.Join(serr, c.Close()); err != nil {
			t.Fatal(err)
		}
	}
	c := take(t, store, "a")
	if c.PriorSteps != 1 || c.PriorTokens != 1 || c.Log.State().Steps != 1 {
		t.Fatalf("bad budget: %+v", c)
	}
	if err := errors.Join(c.Log.Append(session.Event{End: &session.End{}}), c.Close()); err != nil {
		t.Fatal(err)
	}
	if again, err := store.ClaimNext("b"); err != nil || again != nil {
		t.Fatalf("old session revived: %v %v", again, err)
	}
	if err := store.Retry("job"); err != nil {
		t.Fatal(err)
	}
	again := take(t, store, "b")
	defer again.Close()
	if again.Log.State().Steps != 0 || again.PriorSteps != 0 || again.PriorTokens != 0 {
		t.Fatal("retry included a previous run")
	}
}

func TestRetryContinuesAfterLostWorker(t *testing.T) {
	store := testStore(t, "job")
	c := take(t, store, "a")
	report(t, c)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		c = take(t, store, "a")
		_, serr := c.SettleOutcome(Outcome{Code: llm.ReasonWorkerLost, Detail: "gone", MaxRetries: 1})
		if err := errors.Join(serr, c.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Retry("job"); err != nil {
		t.Fatal(err)
	}
	c = take(t, store, "a")
	defer c.Close()
	if c.Log.State().Steps != 1 || len(c.Log.State().Findings) != 1 {
		t.Fatal("progress was lost")
	}
}

func TestCountRetriesAsOneJob(t *testing.T) {
	counts := CountByModel([]Job{{Sessions: []Session{{Model: "m", Verdict: Bad}, {Model: "m", Verdict: Good}}}})
	if len(counts) != 1 || counts[0].Jobs != 1 || counts[0].Bad != 1 || counts[0].Good != 1 {
		t.Fatalf("%+v", counts)
	}
}

func TestRecoveryEnforcesTokenLimitBeforeFinish(t *testing.T) {
	for _, viaRecover := range []bool{true, false} {
		name := "via_claim"
		if viaRecover {
			name = "via_recover"
		}
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			store.Limits.Tokens = 5
			task, _ := kind.Load("", "task")
			if err := store.Add(t.Context(), New{Name: "reply", Kind: task, Brief: []byte("b"), Model: "m"}); err != nil {
				t.Fatal(err)
			}
			c := take(t, store, "m")
			events := finishWith("over budget")[:2]
			events[0].Answer.Tokens = 10 // exceeds store.Limits.Tokens (5)
			for _, e := range events {
				if err := c.Log.Append(e); err != nil {
					t.Fatal(err)
				}
			}
			_ = c.Close() // simulate crash between finish and End
			if viaRecover {
				if err := store.Recover(); err != nil {
					t.Fatal(err)
				}
			} else {
				if again, err := store.ClaimNext("m"); again != nil || err != nil {
					t.Fatalf("ClaimNext = %v, %v", again, err)
				}
			}
			j, err := store.Get("reply")
			if err != nil || j.Phase != Failed || !j.Sessions[0].Ended {
				t.Fatalf("over-budget finish recovered as %+v (err=%v)", j, err)
			}
			if _, err := os.Stat(store.path("reply", "result.txt")); !os.IsNotExist(err) {
				t.Fatalf("result.txt was written for an over-budget failed job")
			}
		})
	}
}
