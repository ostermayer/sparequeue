// Package session keeps the log of one job by one model. The state follows only from the events in the log,
// so a restart sees exactly what the live run saw.
package session

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
)

type Severity string

const (
	High   Severity = "high"
	Medium Severity = "medium"
	Low    Severity = "low"
)

// Finding is a claim of the model. Its text is hostile input for whoever shows it.
type Finding struct {
	Number     int      `json:"number"` // from 1 in each session
	Severity   Severity `json:"severity"`
	Title      string   `json:"title"`
	File       string   `json:"file"`
	Line       int      `json:"line"`
	Details    string   `json:"details"`
	Evidence   string   `json:"evidence"`
	Suggestion string   `json:"suggestion"`
}

// Place is something the model says it checked.
type Place struct {
	File  string `json:"file"`
	Notes string `json:"notes"`
}

// Event is one line of the log. Exactly one of the pointers is set.
type Event struct {
	Time          time.Time `json:"time"`
	Start         *Start    `json:"start,omitempty"`
	Answer        *Answer   `json:"answer,omitempty"`
	PartialTokens *int      `json:"partial_tokens,omitempty"`
	Result        *Result   `json:"result,omitempty"`
	Hint          *Hint     `json:"hint,omitempty"`
	End           *End      `json:"end,omitempty"`
}

type Start struct {
	Model  string `json:"model"`
	Worker string `json:"worker,omitempty"`
}

type Answer struct {
	Message llm.Message `json:"message"`
	Tokens  int         `json:"tokens"`
	Speed   float64     `json:"speed"`
}

// Result answers the oldest open tool call. A finding is part of it, so both are saved or none.
type Result struct {
	CallID  string   `json:"call_id"`
	Text    string   `json:"text"`
	Failed  bool     `json:"failed,omitempty"`
	Finding *Finding `json:"finding,omitempty"`
	Finish  *Finish  `json:"finish,omitempty"`
}

// Finish is a call of `finish` that was accepted. The form of the result decides which field is set.
type Finish struct {
	Checked []Place `json:"checked,omitempty"`
	Text    string  `json:"text,omitempty"`
}

// Hint is a message to a model that answered without a tool call.
type Hint struct {
	Text string `json:"text"`
}

// End closes the session for good. An empty reason means that the job is complete.
type End struct {
	Repeated bool   `json:"repeated,omitempty"` // Only this session exhausted its repeated-call limit.
	Reason   string `json:"reason"`
}

// State is everything that follows from the events.
type State struct {
	Model    string
	Worker   string
	Messages []llm.Message
	Open     []llm.ToolCall // calls without a result yet
	Findings []Finding
	Finish   *Finish // the model ended the job itself
	Steps    int     // answers of the model
	Tokens   int     // that the model wrote
	Reads    int     // different successful calls of the reading tools
	Repeats  int     // of the most frequent call
	Hints    int     // in a row
	Speed    float64
	Started  time.Time
	Last     time.Time
	End      *End

	calls map[llm.Function]int
	read  map[llm.Function]bool
}

func (s *State) apply(event Event) error {
	if s.End != nil {
		return errors.New("an event after the end")
	}
	if (s.Model == "") != (event.Start != nil) {
		return errors.New("the log must begin with one start")
	}
	s.Last = event.Time
	switch {
	case event.Start != nil:
		return s.applyStart(*event.Start, event.Time)
	case event.Answer != nil:
		return s.applyAnswer(*event.Answer)
	case event.PartialTokens != nil:
		s.addTokens(*event.PartialTokens)
	case event.Result != nil:
		return s.applyResult(*event.Result)
	case event.Hint != nil:
		s.Hints++
		s.Messages = append(s.Messages, llm.Message{Role: llm.User, Content: event.Hint.Text})
	case event.End != nil:
		s.End = event.End
	default:
		return errors.New("an empty event")
	}
	return nil
}

func (s *State) applyStart(start Start, when time.Time) error {
	if start.Model == "" {
		return errors.New("a start without a model")
	}
	s.Model, s.Worker, s.Started = start.Model, start.Worker, when
	s.calls, s.read = map[llm.Function]int{}, map[llm.Function]bool{}
	return nil
}

func (s *State) addTokens(tokens int) {
	s.Tokens += min(max(tokens, 0), math.MaxInt-s.Tokens)
}

func (s *State) applyAnswer(answer Answer) error {
	if len(s.Open) > 0 {
		return errors.New("an answer before the results of the last one")
	}
	s.Steps++
	s.addTokens(answer.Tokens)
	s.Speed = answer.Speed
	s.Messages = append(s.Messages, answer.Message)
	s.Open = answer.Message.ToolCalls
	if len(s.Open) > 0 {
		s.Hints = 0
	}
	for _, call := range s.Open {
		s.calls[call.Function]++
		s.Repeats = max(s.Repeats, s.calls[call.Function])
	}
	return nil
}

func (s *State) applyResult(result Result) error {
	if len(s.Open) == 0 || s.Open[0].ID != result.CallID {
		return fmt.Errorf("a result for %q, which is not the oldest open call", result.CallID)
	}
	call := s.Open[0]
	s.Open = s.Open[1:]
	s.Messages = append(s.Messages, llm.Message{Role: llm.ToolRole, Content: result.Text, ToolCallID: result.CallID})
	switch {
	case result.Finding != nil:
		s.Findings = append(s.Findings, *result.Finding)
	case result.Finish != nil:
		s.Finish = result.Finish
	case !result.Failed && !s.read[call.Function]:
		s.read[call.Function] = true
		s.Reads++
	}
	return nil
}
