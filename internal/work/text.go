package work

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/text"
)

// This file is the result "text": `finish` takes all of it at once.

const (
	finishName = "finish"
	maxText    = 200_000
)

var finishTextTool = llm.NewTool(finishName, "Give your result and end the job. Call it once.", `{"type":"object","properties":{
	"result":{"type":"string","description":"The complete result as text"}},"required":["result"]}`)

func finishText(raw string) (session.Result, error) {
	var arguments struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &arguments); err != nil {
		return session.Result{}, fmt.Errorf("wrong arguments, so nothing was saved: %w", err)
	}
	result := strings.TrimSpace(text.Clean(arguments.Result))
	if result == "" {
		return session.Result{}, errors.New("the result is empty")
	}
	if len(result) > maxText {
		return session.Result{}, fmt.Errorf("the result has %d bytes. Shorten it to at most %d", len(result), maxText)
	}
	return session.Result{Text: "The job is complete.", Finish: &session.Finish{Text: result}}, nil
}
