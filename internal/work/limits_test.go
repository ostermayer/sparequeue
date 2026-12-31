package work

import (
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
)

func TestOtherModelsShareTheBudget(t *testing.T) {
	for _, limit := range []string{"steps", "tokens"} {
		t.Run(limit, func(t *testing.T) {
			w, _ := testWork(t, fake.Steps(read, finish))
			if limit == "steps" {
				w.PriorSteps = w.Limits.Steps - 1
			} else {
				w.PriorTokens = w.Limits.Tokens - 20
			}
			if err := w.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			state := w.Log.State()
			if state.Steps != 1 || !strings.Contains(state.End.Reason, limit) {
				t.Fatalf("%d steps, %q", state.Steps, state.End.Reason)
			}
		})
	}
}

func TestAnOverBudgetFinishCannotWin(t *testing.T) {
	w, _ := testWork(t, fake.Steps(read, report, finish))
	w.Limits.Tokens = 59
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	s := w.Log.State()
	if len(s.Findings) != 1 || s.Finish != nil || !strings.Contains(s.End.Reason, "59 tokens") {
		t.Fatalf("%+v", s)
	}
}

func TestFinishNeedsNotes(t *testing.T) {
	incomplete := fake.Call("finish", map[string]any{"checked": []any{map[string]string{"file": "main.go", "notes": " "}}})
	w, _ := testWork(t, fake.Steps(read, incomplete, fake.Reply{Break: true}))
	if err := w.Run(t.Context()); err == nil || !strings.Contains(lastResult(w.Log.State()), "notes") {
		t.Fatalf("finish without notes: %v", err)
	}
}

func TestCanonicalDuplicatePathAndFirstStepContextFull(t *testing.T) {
	// ./main.go and main.go are the same file and must be deduplicated.
	w, _ := testWork(t, fake.Steps(with("file", "./main.go"), with("file", "main.go"), fake.Reply{Break: true}))
	_ = w.Run(t.Context())
	if s := w.Log.State(); len(s.Findings) != 1 || s.Findings[0].File != "main.go" || !strings.Contains(lastResult(s), "already") {
		t.Fatalf("duplicate path not canonicalized: %+v", s.Findings)
	}
	// ErrContextFull on step 0 returns an error instead of ending the session permanently.
	w2, _ := testWork(t, fake.Steps(fake.Reply{Status: 400}))
	if err := w2.Run(t.Context()); err == nil || w2.Log.State().End != nil {
		t.Fatalf("step-0 context full ended permanently: err=%v end=%+v", err, w2.Log.State().End)
	}
	// Custom kind with no tools omits codePrompt.
	w3, _ := testWork(t, fake.Steps(finish))
	w3.Kind.Tools = nil
	if strings.Contains(w3.prompt(), "read the files") {
		t.Fatalf("codePrompt included when Kind.Tools is empty")
	}
}
