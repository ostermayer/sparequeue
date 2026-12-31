// Package llm talks to llama-server. Everything that comes back is untrusted and limited.
package llm

import (
	"encoding/json"
	"errors"
)

// The ways in which an answer can fail for good. Every other error can go away with another try.
var (
	ErrTooLong      = errors.New("the answer is longer than the limit")
	ErrIdle         = errors.New("the model made no progress in time")
	ErrContextFull  = errors.New("the conversation no longer fits into the context of the model")
	ErrBusy         = errors.New("the worker is busy or paused")
	ErrModelChanged = errors.New("the model changed")
)

type Role string

const (
	System    Role = "system"
	User      Role = "user"
	Assistant Role = "assistant"
	ToolRole  Role = "tool"
)

type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content"`
	Reasoning  string     `json:"reasoning_content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON as text, as the API wants it
}

// Tool describes a tool to the model.
type Tool struct {
	Type     string     `json:"type"`
	Function Definition `json:"function"`
}

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// NewTool builds a description from a JSON schema of the parameters.
func NewTool(name, description, parameters string) Tool {
	return Tool{Type: "function", Function: Definition{name, description, json.RawMessage(parameters)}}
}

type Usage struct {
	Prompt     int `json:"prompt_tokens"`
	Completion int `json:"completion_tokens"`
}

type Answer struct {
	Message      Message
	Usage        Usage
	Speed        float64 // tokens per second, measured here
	FinishReason string
}

// MachineState is what a worker says about itself.
type MachineState string

const (
	Starting  MachineState = "starting"
	Ready     MachineState = "ready"
	Available MachineState = "available"
	Loading   MachineState = "loading"
	Working   MachineState = "working"
	Asleep    MachineState = "asleep"
	Paused    MachineState = "paused"
	Problem   MachineState = "problem"
	Inactive  MachineState = "inactive"
	Gone      MachineState = "gone" // only the hub says this
)

// Status is the answer of a worker to GET /status.
type Status struct {
	Model   string       `json:"model"`
	State   MachineState `json:"state"`
	Reason  Reason       `json:"reason,omitempty"`  // fixed worker code: model_crashed, sandbox_failed, power, machine_problem
	Context int          `json:"context,omitempty"` // slot context window in tokens
}
