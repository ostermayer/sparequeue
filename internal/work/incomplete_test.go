package work

import (
	"errors"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestIncompleteAnswerBudget(t *testing.T) {
	const call = `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"read","arguments":"{\"path\":"}}]}}]}
`
	const cut = `data: {"choices":[{"delta":{},"finish_reason":"length"}]}
`
	const usage = `data: {"usage":{"completion_tokens":40}}
`
	for _, tc := range []struct {
		name, raw string
		tokens    int
		cause     error
	}{
		{"reported", call + cut + usage, 40, llm.ErrCutOff},
		{"estimated", call + cut, 4, llm.ErrCutOff},
		{"interrupted", call, 4, llm.ErrStreamEnded},
		{"invalid", call + "data: ?\n", 4, llm.ErrWrongFormat},
		{"server error", call + `data: {"error":"exceed_context_size","usage":{"completion_tokens":40}}`, 40, llm.ErrContextFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkIncomplete(t, tc.raw, tc.tokens, tc.cause)
		})
	}
}

func checkIncomplete(t *testing.T, raw string, tokens int, cause error) {
	t.Helper()
	w, path := testWork(t, fake.Steps(fake.Reply{Raw: raw}))
	w.PriorTokens = w.Limits.Tokens - tokens
	if err := w.Run(t.Context()); !errors.Is(err, cause) {
		t.Fatalf("got %v, want %v", err, cause)
	}
	if err := w.Log.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := session.Resume(path)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	w.Log = log
	s := log.State()
	if s.Tokens != tokens || s.Steps != 0 || len(s.Open) != 0 || len(s.Messages) != 0 || s.End != nil {
		t.Fatalf("want only %d tokens, got %+v", tokens, s)
	}
	if err := w.Run(t.Context()); err != nil || s.End == nil || !strings.Contains(s.End.Reason, "tokens") {
		t.Fatalf("retry exceeded token budget: err=%v end=%+v", err, s.End)
	}
}
