package queue

import (
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
)

var review, _ = kind.Load("", "review")

func answerWithCall() session.Event {
	call := llm.ToolCall{Type: "function", Function: llm.Function{Name: "report_finding", Arguments: "{}"}}
	return session.Event{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}, Tokens: 1}}
}

func finishWith(text string) []session.Event {
	call := llm.ToolCall{Type: "function", Function: llm.Function{Name: "finish", Arguments: "{}"}}
	return []session.Event{
		{Answer: &session.Answer{Message: llm.Message{Role: llm.Assistant, ToolCalls: []llm.ToolCall{call}}}},
		{Result: &session.Result{Finish: &session.Finish{Text: text}}},
		{End: &session.End{}},
	}
}
