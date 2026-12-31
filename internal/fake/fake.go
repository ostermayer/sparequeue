// Package fake is a llama-server for tests: it streams answers from a script and never runs a model.
package fake

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
)

// Reply is one answer. The special ones test the limits.
type Reply struct {
	Text    string
	Calls   []llm.Function
	Endless bool          // text without an end
	Hang    bool          // no text and no end
	Break   bool          // the connection ends in the middle
	Status  int           // an HTTP error instead of an answer
	Raw     string        // this exact stream instead
	Delay   time.Duration // before the answer
}

// Call is a short form for a reply with one tool call.
func Call(name string, arguments any) Reply {
	data, _ := json.Marshal(arguments)
	return Reply{Calls: []llm.Function{{Name: name, Arguments: string(data)}}}
}

// Script decides the reply from the conversation so far.
type Script func(messages []llm.Message) Reply

// Steps replies in a fixed order, by the number of answers in the conversation. It repeats the last one.
func Steps(replies ...Reply) Script {
	return func(messages []llm.Message) Reply { return replies[min(Answers(messages), len(replies)-1)] }
}

// Answers counts the answers of the model in a conversation.
func Answers(messages []llm.Message) int {
	count := 0
	for _, message := range messages {
		if message.Role == llm.Assistant {
			count++
		}
	}
	return count
}

// Server has the endpoints of llama-server that SpareQueue uses.
type Server struct {
	Script     Script
	TextResult string // optional answer when the kind asks for a text
	Key        string // empty: no key needed
	Requests   atomic.Int64
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/health" {
		fmt.Fprintln(w, `{"status":"ok"}`)
		return
	}
	if s.Key != "" && r.Header.Get("Authorization") != "Bearer "+s.Key {
		http.Error(w, "no valid key", http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/props":
		fmt.Fprintln(w, `{"is_sleeping":false}`)
	case "/v1/chat/completions":
		s.chat(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Messages []llm.Message `json:"messages"`
		Tools    []llm.Tool    `json:"tools"`
		Stream   bool          `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.Requests.Add(1)
	if !request.Stream {
		fmt.Fprintln(w, `{"usage":{"completion_tokens":2}}`)
		return
	}
	reply := s.Script(request.Messages)
	if s.TextResult != "" && asksForText(request.Tools) {
		reply = Call("finish", map[string]string{"result": s.TextResult})
	}
	select {
	case <-time.After(reply.Delay):
	case <-r.Context().Done():
		return
	}
	if reply.Status != 0 {
		http.Error(w, `{"error":{"type":"exceed_context_size_error"}}`, reply.Status)
		return
	}
	stream(w, r, reply)
}

func stream(w http.ResponseWriter, r *http.Request, reply Reply) {
	w.Header().Set("Content-Type", "text/event-stream")
	send := func(event string) {
		fmt.Fprintf(w, "data: %s\n\n", event)
		_ = http.NewResponseController(w).Flush()
	}
	switch {
	case reply.Raw != "":
		fmt.Fprint(w, reply.Raw)
	case reply.Hang:
		send(delta(map[string]any{"role": "assistant"}))
		<-r.Context().Done()
	case reply.Endless:
		for r.Context().Err() == nil {
			send(delta(map[string]any{"content": "and so on "}))
		}
	case reply.Break:
		send(delta(map[string]any{"content": "half"}))
	default:
		sendWhole(send, reply)
	}
}

func sendWhole(send func(string), reply Reply) {
	send(delta(map[string]any{"content": reply.Text}))
	for i, call := range reply.Calls {
		half := len(call.Arguments) / 2
		send(delta(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"name": call.Name, "arguments": call.Arguments[:half]}}}}))
		send(delta(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]any{"arguments": call.Arguments[half:]}}}}))
	}
	send(`{"choices":[{"delta":{},"finish_reason":"stop"}]}`)
	send(`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
	send("[DONE]")
}

func delta(fields map[string]any) string {
	data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": fields}}})
	return string(data)
}

func asksForText(tools []llm.Tool) bool {
	for _, tool := range tools {
		if tool.Function.Name != "finish" {
			continue
		}
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if json.Unmarshal(tool.Function.Parameters, &schema) == nil {
			return schema.Properties["result"] != nil
		}
	}
	return false
}
