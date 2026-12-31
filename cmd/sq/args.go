package main

import (
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

type command struct {
	values                                         []string
	action, sub, name                              string
	json, public, yes, all, wait, script, repaste  bool
	message                                        string
	address                                        string
	kind, model, repo, revision, brief, workerName string
	id, note                                       string
	verdict                                        queue.Verdict
	errOut                                         io.Writer
}

var findingID = regexp.MustCompile(`^[1-9][0-9]*\.[1-9][0-9]*$`)

func parse(args []string) (command, error) {
	if len(args) == 0 {
		return command{action: "home"}, nil
	}
	c := command{action: args[0]}
	rest := args[1:]
	switch c.action {
	case "--help", "-h":
		c.action = "help"
	case "--version":
		c.action = "version"
	case "help":
		if len(rest) > 0 {
			c.name = rest[0]
			if _, err := details(c.name); err != nil {
				return c, err
			}
			rest = rest[1:]
		}
	case "ls":
		c.action = "list"
	case "start", "stop", "pause", "resume", "status", "version", "list", "kinds", "ui", "tray", "leave":
	case "setup":
		return c, c.setupArgs(rest)
	case "models":
		return c, c.modelsArgs(rest)
	case "machines":
		return c, c.machinesArgs(rest)
	case "review", "ask":
		err := c.sendArgs(rest)
		return c, err
	case "invite", "workers":
		c.sub = c.action
		err := c.poolArgs(rest)
		return c, err
	case "model":
		return c, c.modelArgs(rest)
	case "desktop":
		if len(rest) != 1 {
			return c, errors.New("use desktop install or remove")
		}
		c.name = rest[0]
		switch c.name {
		case "install", "remove", "start", "pause", "stop", "open":
			return c, nil
		}
		return c, errors.New("unknown desktop action")
	case "hub":
		if len(rest) == 0 {
			return c, errors.New("start this computer with sq start or run a foreground service with sq hub run")
		}
		if rest[0] == "login" {
			return loginArgs(c, rest)
		}
		if rest[0] == "run" && len(rest) == 1 {
			return c, nil
		}
		if rest[0] != "listen" {
			return c, errors.New("see sq help hub or use sq workers")
		}
		c.sub = "listen"
		err := c.poolArgs(rest[1:])
		return c, err
	case "join":
		err := c.joinArgs(rest)
		return c, err
	case "worker":
		if len(rest) > 0 {
			switch rest[0] {
			case "login":
				return loginArgs(c, rest)
			case "power", "answer":
				if rest[0] == "answer" && len(rest) != 3 {
					return c, errors.New("worker answer needs ID and choice")
				}
				c.name, c.values = rest[0], rest[1:]
				return c, nil
			}
		}
		if len(rest) != 1 {
			return c, errors.New("worker needs one action")
		}
		switch rest[0] {
		case "test", "control", "run", "inactive":
			c.name = rest[0]
			return c, nil
		}
		return c, fmt.Errorf("unknown worker action %q", rest[0])
	case "watch":
		if len(rest) != 1 || rest[0] != "--json" {
			return c, errors.New("watch needs --json")
		}
		return c, nil
	case "history":
		return c, c.historyArgs(rest)
	case "retry":
		return c, c.retryArgs(rest)
	case "add", "mark", "show", "wait", "remove", "accept":
		err := c.jobArgs(rest)
		return c, err
	default:
		return c, suggest(c.action)
	}
	if len(rest) != 0 {
		return c, fmt.Errorf("%s takes no arguments", c.action)
	}
	return c, nil
}

func (c *command) poolArgs(args []string) error {
	if c.sub == "workers" && len(args) > 0 {
		switch args[0] {
		case "remove", "models", "resume", "accept", "refuse":
			c.sub, args = args[0], args[1:]
		default:
			return errors.New("use sq help workers")
		}
	}
	switch c.sub {
	case "listen":
		if len(args) > 0 && args[0] == "--public" {
			c.public, args = true, args[1:]
		}
		if len(args) == 0 || len(args) > 4 || args[0] == "" || strings.HasPrefix(args[0], "-") {
			return errors.New("hub listen expects [--public] ADDRESS:PORT or off")
		}
		if args[0] == "off" && (c.public || len(args) != 1) {
			return errors.New("hub listen off takes no --public flag")
		}
		c.address, c.values = args[0], args
		return nil
	case "invite":
		if len(args) > 1 {
			return errors.New("sq invite takes at most one worker name")
		}
		if len(args) == 1 {
			if !config.ValidName(args[0]) {
				return errors.New("expected a worker name of 1 to 63 lowercase letters, digits or hyphens")
			}
			c.name = args[0]
		}
		return nil
	case "models":
		if len(args) == 0 || !config.ValidName(args[0]) {
			return errors.New("sq workers models expects a valid worker name")
		}
		c.name, c.values = args[0], args[1:]
		for _, model := range c.values {
			if !llm.ValidModel(model) {
				return errors.New("invalid model name")
			}
		}
		return nil
	case "workers":
		if len(args) != 0 {
			return errors.New("hub workers takes no arguments")
		}
		return nil
	case "remove":
		if len(args) == 2 && (args[0] == "--yes" || args[1] == "--yes") {
			c.yes = true
			if args[0] == "--yes" {
				args = args[1:]
			} else {
				args = args[:1]
			}
		}
		if len(args) != 1 || !config.ValidName(args[0]) {
			return errors.New("sq workers remove expects a valid worker name")
		}
		c.name = args[0]
		return nil
	case "resume":
		return c.resumeWorkerArgs(args)
	case "accept", "refuse":
		return c.workerGuardArgs(args)
	default:
		return fmt.Errorf("unknown hub action %q", c.sub)
	}
}

func (c *command) joinArgs(args []string) error {
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		if args[0] == "--public" {
			c.public, args = true, args[1:]
			continue
		}
		key, value, found := strings.Cut(args[0], "=")
		args = args[1:]
		if !found && len(args) > 0 {
			value, args = args[0], args[1:]
		}
		if key != "--name" || c.name != "" || !config.ValidName(value) {
			return errors.New("use sq join [--name NAME] [--public] or sq join -")
		}
		c.name = value
	}
	if len(args) > 0 {
		c.script = len(args) == 1 && args[0] == "-"
		c.repaste = !c.script
	}
	return nil
}

func (c *command) jobArgs(args []string) error {
	if c.action == "add" {
		for len(args) > 0 && strings.HasPrefix(args[0], "-") {
			key, value, found := strings.Cut(args[0], "=")
			args = args[1:]
			if !found && len(args) > 0 {
				value, args = args[0], args[1:]
			}
			if value == "" || (!found && strings.HasPrefix(value, "-")) {
				return fmt.Errorf("missing value for %s", key)
			}
			switch {
			case key == "--kind" && c.kind == "" && config.ValidName(value):
				c.kind = value
			case key == "--model" && c.model == "" && llm.ValidModel(value):
				c.model = value
			case key == "--on" && c.workerName == "" && config.ValidName(value):
				c.workerName = value
			default:
				return fmt.Errorf("invalid or repeated option %s", key)
			}
		}
		if c.kind == "" {
			c.kind = "review"
		}
	}
	if c.action == "show" && len(args) > 0 && args[0] == "--json" {
		c.json = true
		args = args[1:]
	}
	if c.action == "show" && len(args) == 0 {
		return nil
	}
	if len(args) == 0 || !config.ValidName(args[0]) {
		return errors.New("expected a name of 1 to 63 lowercase letters, digits or hyphens, starting with a letter or digit")
	}
	c.name, args = args[0], args[1:]
	switch c.action {
	case "add":
		return c.addArgs(args)
	case "mark":
		return c.markArgs(args)
	}
	if len(args) != 0 {
		return fmt.Errorf("extra arguments for %s", c.action)
	}
	return nil
}

func (c *command) addArgs(args []string) error {
	if len(args) == 3 {
		c.repo, c.revision, args = args[0], args[1], args[2:]
		if c.repo == "" || c.revision == "" || strings.HasPrefix(c.repo, "-") || strings.HasPrefix(c.revision, "-") {
			return errors.New("invalid repository or revision")
		}
	} else if c.kind == "review" {
		return errors.New("review needs a repository and revision")
	}
	if len(args) != 1 || args[0] == "" || (args[0] != "-" && strings.HasPrefix(args[0], "-")) {
		return errors.New("expected a brief file or -")
	}
	c.brief = args[0]
	return nil
}
