package work

import (
	"errors"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/fake"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestRetryHintSentOnceAndPriorFindingsNotDoubled(t *testing.T) {
	var seenHint int
	w, _ := testWork(t, func(messages []llm.Message) fake.Reply {
		for _, m := range messages {
			if m.Role == llm.User && strings.Contains(m.Content, "shorter") {
				seenHint++
			}
		}
		switch fake.Answers(messages) {
		case 0:
			return read
		case 1:
			return report // exact duplicate of PriorFindings[0]
		default:
			return finish
		}
	})
	w.RetryHint = "Give a shorter answer."
	w.PriorFindings = []session.Finding{{
		Number:     1,
		Severity:   session.High,
		Title:      "wrong [31mtitle",
		File:       "main.go",
		Line:       2,
		Details:    "d",
		Evidence:   "e",
		Suggestion: "s",
	}}
	if err := w.Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if seenHint != 1 {
		t.Fatalf("RetryHint sent %d times, want 1", seenHint)
	}
	s := w.Log.State()
	if len(s.Findings) != 0 {
		t.Fatalf("duplicate prior finding was saved again: %+v", s.Findings)
	}
	if s.Finish == nil {
		t.Fatalf("review did not finish: %+v", s)
	}
}

func TestCutOffAndWrongFormatAfterStepOneReturnError(t *testing.T) {
	cutReply := fake.Reply{Raw: `data: {"choices":[{"delta":{"content":"half"},"finish_reason":"length"}]}` + "\n\ndata: [DONE]\n\n"}
	badFormat := fake.Reply{Raw: `data: {"choices":[{"delta":{"content":"x"},"finish_reason":"weird"}]}` + "\n\ndata: [DONE]\n\n"}
	for name, tc := range map[string]struct {
		reply fake.Reply
		want  error
	}{
		"cut_off":      {cutReply, llm.ErrCutOff},
		"wrong_format": {badFormat, llm.ErrWrongFormat},
	} {
		w, _ := testWork(t, func(messages []llm.Message) fake.Reply {
			if fake.Answers(messages) == 0 {
				return report
			}
			return tc.reply
		})
		err := w.Run(t.Context())
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s: err=%v, want %v", name, err, tc.want)
		}
		if s := w.Log.State(); s.End != nil || len(s.Findings) != 1 {
			t.Fatalf("%s: ended session or lost finding: end=%+v findings=%d", name, s.End, len(s.Findings))
		}
	}
}
