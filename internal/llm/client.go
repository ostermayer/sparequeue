package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/text"
)

const (
	base            = "http://worker" // the name is not used: the client connects to a UNIX socket
	statusTimeout   = 10 * time.Second
	maxStatusBytes  = 64 << 10
	maxErrorBytes   = 4 << 10
	maxModelName    = 200
	eventExtraBytes = 64 << 10 // JSON around the text of one event
)

// Client asks one worker.
type Client struct {
	HTTP             *http.Client
	Model            string // expected label for this conversation
	Job              string // active job name, sent via Sparequeue-Job header
	Kind             string // active job kind, sent via Sparequeue-Kind header
	MaxTokens        int
	MaxAnswer        int           // bytes
	Idle             time.Duration // without a new piece of the answer
	MaxDuration      time.Duration // total wall-clock cap for one answer (0 defaults to 4*Idle)
	LastRequestBytes int           // encoded byte size of the last chat request
}

// Status asks what the worker does. It doesn't wake a sleeping model.
func (c *Client) Status(ctx context.Context) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/status", nil)
	if err != nil {
		return Status{}, err
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return Status{}, err
	}
	defer response.Body.Close()
	var status Status
	if response.StatusCode != http.StatusOK {
		return Status{}, serverError(response)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxStatusBytes)).Decode(&status); err != nil {
		return Status{}, err
	}
	return status, status.check()
}

// ValidModel compares a model label exactly, including on a resumed session.
func ValidModel(name string) bool {
	return name != "" && len(name) <= maxModelName && name == text.Line(name)
}

func (s *Status) check() error {
	switch s.State {
	case Starting, Ready, Available, Loading, Working, Asleep, Paused, Problem, Inactive:
	default:
		return errors.New("the worker sent an unknown state")
	}
	if !ValidModel(s.Model) && !(s.State == Inactive && s.Model == "") {
		return errors.New("the worker sent no valid model name")
	}
	s.Reason = ParseWorkerReason(string(s.Reason))
	if s.Context < 0 {
		s.Context = 0
	}
	return nil
}

type chatRequest struct {
	MaxTokens     int       `json:"max_tokens,omitempty"`
	Messages      []Message `json:"messages"`
	Tools         []Tool    `json:"tools"`
	Stream        bool      `json:"stream"`
	StreamOptions struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// Answer includes usage even on stream errors, so a retry cannot spend the same tokens twice.
func (c *Client) Answer(ctx context.Context, messages []Message, tools []Tool) (Answer, error) {
	body := chatRequest{MaxTokens: c.MaxTokens, Messages: messages, Tools: tools, Stream: true}
	body.StreamOptions.IncludeUsage = true
	data, err := json.Marshal(body)
	if err != nil {
		return Answer{}, err
	}
	c.LastRequestBytes = len(data)
	idle, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(c.Idle, func() { cancel(ErrIdle) })
	defer timer.Stop()
	totalCap := c.MaxDuration
	if totalCap <= 0 && c.Idle > 0 {
		totalCap = 4 * c.Idle
	}
	if totalCap > 0 {
		totalTimer := time.AfterFunc(totalCap, func() { cancel(ErrIdle) })
		defer totalTimer.Stop()
	}
	answer, err := c.stream(idle, data, func() { timer.Reset(c.Idle) })
	if err != nil && context.Cause(idle) != nil {
		return answer, context.Cause(idle) // the reason, not the broken connection that follows from it
	}
	return answer, err
}

func (c *Client) stream(ctx context.Context, body []byte, progress func()) (Answer, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Answer{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	if c.Model != "" {
		request.Header.Set("Sparequeue-Model", c.Model)
	}
	if c.Job != "" {
		request.Header.Set("Sparequeue-Job", c.Job)
	}
	if c.Kind != "" {
		request.Header.Set("Sparequeue-Kind", c.Kind)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return Answer{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return Answer{}, serverError(response)
	}
	parts := collector{limit: c.MaxAnswer}
	if err := parts.read(response.Body, progress); err != nil {
		return Answer{Usage: parts.measuredUsage()}, err
	}
	return parts.answer(), nil
}

// Finished tells the worker that job ended so it can apply its idle unload policy.
func (c *Client) Finished(ctx context.Context, job string) error {
	return c.FinishedOutcome(ctx, job, "")
}

// FinishedOutcome tells the worker that job ended with outcome ("ended" or "interrupted").
func (c *Client) FinishedOutcome(ctx context.Context, job, outcome string) error {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/finished", nil)
	if err != nil {
		return err
	}
	if job != "" {
		request.Header.Set("Sparequeue-Job", job)
	}
	if outcome != "" {
		request.Header.Set("Sparequeue-Outcome", outcome)
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound || response.StatusCode < http.StatusBadRequest {
		return nil
	}
	return serverError(response)
}

// read takes server-sent events until "[DONE]".
func (c *collector) read(body io.Reader, progress func()) error {
	maxStream := int64(4*c.limit + eventExtraBytes)
	limited := &io.LimitedReader{R: body, N: maxStream + 1}
	lines := bufio.NewScanner(limited)
	lines.Buffer(nil, c.limit+eventExtraBytes)
	for lines.Scan() {
		if limited.N <= 0 {
			return ErrTooLong
		}
		data, isData := strings.CutPrefix(lines.Text(), "data:")
		if data = strings.TrimSpace(data); !isData || data == "" {
			continue
		}
		if data == "[DONE]" {
			break
		}
		var part chunk
		if err := json.Unmarshal([]byte(data), &part); err != nil {
			return fmt.Errorf("%w: %w", ErrWrongFormat, err)
		}
		if more, err := c.add(part); err != nil {
			return err
		} else if more {
			progress()
		}
	}
	return c.finishError(lines.Err(), limited.N)
}

func (c *collector) finishError(err error, remaining int64) error {
	if errors.Is(err, bufio.ErrTooLong) || remaining <= 0 {
		return ErrTooLong
	}
	if err != nil {
		return err
	}
	switch c.finishReason {
	case "stop", "tool_calls":
		return nil
	case "length":
		return ErrCutOff
	case "":
		return ErrStreamEnded
	default:
		return fmt.Errorf("%w: finish_reason %q", ErrWrongFormat, text.Cut(text.Line(c.finishReason), 64))
	}
}

func serverError(response *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes))
	msg := text.Cut(text.Line(string(data)), 500)
	reason := ParseWorkerReason(response.Header.Get("Sparequeue-Reason"))
	switch reason {
	case ReasonStopped:
		return fmt.Errorf("%w: %s", ErrStopped, msg)
	case ReasonPower:
		return fmt.Errorf("%w: %s", ErrPower, msg)
	case ReasonModelCrashed:
		return fmt.Errorf("%w: %s", ErrModelCrashed, msg)
	case ReasonSandboxFailed:
		return fmt.Errorf("%w: %s", ErrSandboxFailed, msg)
	case ReasonMachineProblem:
		return fmt.Errorf("%w: %s", ErrMachineProblem, msg)
	}
	switch response.StatusCode {
	case http.StatusServiceUnavailable:
		return fmt.Errorf("%w: %s", ErrBusy, msg)
	case http.StatusConflict:
		return fmt.Errorf("%w: %s", ErrModelChanged, msg)
	}
	return errorFrom(fmt.Sprintf("status %d: %s", response.StatusCode, data))
}

func errorFrom(message string) error {
	if strings.Contains(message, "exceed_context_size") {
		return ErrContextFull
	}
	return fmt.Errorf("the worker answered with an error: %s", text.Cut(text.Line(message), 500))
}
