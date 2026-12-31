package llm

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

const (
	maxCalls         = 16  // in one answer. More would flood the context with results.
	invalidCallBytes = 200 // of wrong JSON that the model sees again
)

// InvalidArguments is the name of the only field in the arguments of a call that was not valid JSON.
const InvalidArguments = "invalid_json"

var toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// chunk is one event of the stream.
type chunk struct {
	Choices []struct {
		Delta        delta  `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *Usage          `json:"usage"`
	Error json.RawMessage `json:"error"`
}

type delta struct {
	Content   string `json:"content"`
	Reasoning string `json:"reasoning_content"`
	ToolCalls []struct {
		Index    int      `json:"index"`
		Function Function `json:"function"`
	} `json:"tool_calls"`
}

// collector puts the pieces of an answer together.
type collector struct {
	content, reasoning strings.Builder
	calls              []*callBuilder
	usage              Usage
	bytes, limit       int
	first, last        time.Time
	finishReason       string
}

type callBuilder struct{ name, arguments strings.Builder }

// add reports whether the chunk brought anything new. An empty chunk is no progress.
func (c *collector) add(part chunk) (progress bool, err error) {
	if part.Usage != nil {
		c.usage = *part.Usage
	}
	if part.Error != nil {
		return false, errorFrom(string(part.Error))
	}
	before := c.bytes
	for _, choice := range part.Choices {
		c.addDelta(choice.Delta)
		if choice.FinishReason != "" {
			c.finishReason = choice.FinishReason
		}
	}
	if c.bytes > c.limit {
		return false, ErrTooLong
	}
	if c.bytes == before {
		return false, nil
	}
	c.last = time.Now()
	if c.first.IsZero() {
		c.first = c.last
	}
	return true, nil
}

func (c *collector) addDelta(d delta) {
	c.bytes += len(d.Content) + len(d.Reasoning)
	c.content.WriteString(d.Content)
	c.reasoning.WriteString(d.Reasoning)
	for _, call := range d.ToolCalls {
		c.bytes += len(call.Function.Name) + len(call.Function.Arguments)
		if call.Index == len(c.calls) && call.Index < maxCalls {
			c.calls = append(c.calls, &callBuilder{})
		}
		if call.Index < 0 || call.Index >= len(c.calls) {
			continue
		}
		c.calls[call.Index].name.WriteString(call.Function.Name)
		c.calls[call.Index].arguments.WriteString(call.Function.Arguments)
	}
}

func (c *collector) measuredUsage() Usage {
	usage := c.usage
	// A dishonest or old server must not under-report tokens below ~4 bytes/token.
	if c.bytes > 0 || c.finishReason != "" {
		usage.Completion = max(usage.Completion, c.bytes/4+1)
	}
	return usage
}

func (c *collector) answer() Answer {
	message := Message{Role: Assistant, Content: c.content.String(), Reasoning: c.reasoning.String()}
	for _, call := range c.calls {
		message.ToolCalls = append(message.ToolCalls, ToolCall{
			Type:     "function",
			Function: cleanCall(call.name.String(), call.arguments.String()),
		})
	}
	usage := c.measuredUsage()
	speed := 0.0
	if seconds := c.last.Sub(c.first).Seconds(); seconds > 0 {
		speed = float64(usage.Completion) / seconds
	}
	return Answer{Message: message, Usage: usage, Speed: speed, FinishReason: c.finishReason}
}

// cleanCall makes a call that the server accepts as part of the conversation. Its chat template fails on a call
// with wrong JSON, and then the whole review would be lost.
func cleanCall(name, arguments string) Function {
	if !toolName.MatchString(name) {
		name = "unknown"
	}
	var object map[string]any
	if json.Unmarshal([]byte(arguments), &object) != nil || object == nil {
		if len(arguments) > invalidCallBytes {
			arguments = arguments[:invalidCallBytes]
		}
		object = map[string]any{InvalidArguments: strings.ToValidUTF8(arguments, "")}
	}
	sorted, _ := json.Marshal(object) // the same call always has the same text, so repeats can be counted
	return Function{Name: name, Arguments: string(sorted)}
}
