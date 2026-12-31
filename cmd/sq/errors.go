package main

import (
	"errors"
	"os"
	"strings"

	"github.com/ostermayer/sparequeue/internal/text"
)

func nextStep(c command, err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	s = text.Line(s)
	if strings.Contains(s, "sq ") || strings.HasPrefix(s, "The hub did not answer") {
		return s
	}
	if strings.Contains(s, "config.json:") {
		return "check your settings and run sq status"
	}
	switch c.action {
	case "wait", "show", "mark", "remove", "retry":
		if errors.Is(err, os.ErrNotExist) {
			return "choose an existing job from sq list"
		}
	case "join":
		return "check the invite and run sq join"
	case "start", "pause", "stop", "resume":
		return s + ", check sq status"
	}
	if _, ok := usage[c.action]; ok {
		return strings.TrimRight(s, ".") + ", see sq help " + c.action
	}
	return s
}
