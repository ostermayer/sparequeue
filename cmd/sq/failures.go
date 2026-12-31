package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func (c *command) retryArgs(args []string) error {
	for len(args) > 0 {
		if strings.HasPrefix(args[0], "-") {
			key, value, found := strings.Cut(args[0], "=")
			args = args[1:]
			if !found && len(args) > 0 {
				value, args = args[0], args[1:]
			}
			if value == "" || (!found && strings.HasPrefix(value, "-")) {
				return fmt.Errorf("missing value for %s", key)
			}
			switch {
			case key == "--on" && c.workerName == "" && config.ValidName(value):
				c.workerName = value
			case key == "--model" && c.model == "" && llm.ValidModel(value):
				c.model = value
			default:
				return fmt.Errorf("invalid or repeated option %s", key)
			}
			continue
		}
		if c.name != "" {
			return errors.New("extra arguments for retry")
		}
		if !config.ValidName(args[0]) {
			return errors.New("expected a name of 1 to 63 lowercase letters, digits or hyphens, starting with a letter or digit")
		}
		c.name, args = args[0], args[1:]
	}
	if c.name == "" {
		return errors.New("use sq retry NAME [--on WORKER] [--model MODEL]")
	}
	return nil
}

func (c *command) resumeWorkerArgs(args []string) error {
	if len(args) != 1 || !config.ValidName(args[0]) {
		return errors.New("sq workers resume expects a valid worker name")
	}
	c.name = args[0]
	return nil
}

func (c *command) markArgs(args []string) error {
	if len(args) > 0 && findingID.MatchString(args[0]) {
		c.id, args = args[0], args[1:]
	}
	if len(args) < 1 || len(args) > 2 {
		return errors.New("expected a verdict and an optional note")
	}
	c.verdict = queue.Verdict(args[0])
	if len(args) == 2 {
		c.note = args[1]
	}
	if c.id != "" && (c.verdict == queue.Real || c.verdict == queue.Wrong) {
		return nil
	}
	if c.id == "" && (c.verdict == queue.Good || c.verdict == queue.Bad) {
		return nil
	}
	return errors.New("use FINDING real|wrong for a finding or good|bad for text")
}
