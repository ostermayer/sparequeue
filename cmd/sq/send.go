package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
)

func (c *command) sendArgs(args []string) error {
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if !strings.HasPrefix(arg, "--") {
			if c.message != "" || strings.TrimSpace(arg) == "" {
				return fmt.Errorf("quote the text as one argument to sq %s", c.action)
			}
			c.message = arg
			continue
		}
		if arg == "--wait" && !c.wait {
			c.wait = true
			continue
		}
		key, value, has := strings.Cut(arg, "=")
		if !has && len(args) > 0 {
			value, args = args[0], args[1:]
			if strings.HasPrefix(value, "--") {
				value = ""
			}
		}
		switch {
		case key == "--name" && c.name == "" && config.ValidName(value):
			c.name = value
		case key == "--model" && c.model == "" && llm.ValidModel(value):
			c.model = value
		case key == "--on" && c.workerName == "" && config.ValidName(value):
			c.workerName = value
		case key == "--rev" && c.action == "review" && c.revision == "" && value != "" && !strings.HasPrefix(value, "-"):
			c.revision = value
		case key == "--file" && c.brief == "" && value != "":
			c.brief = value
		default:
			return fmt.Errorf("check the options with sq help %s", c.action)
		}
	}
	if (c.brief == "") == (c.message == "") {
		return fmt.Errorf("give sq %s quoted text or --file PATH", c.action)
	}
	c.kind = "task"
	if c.action == "review" {
		c.kind, c.repo = "review", "."
		if c.revision == "" {
			c.revision = "HEAD"
		}
	}
	if c.name == "" {
		c.name = c.action + "-" + time.Now().Format("150405") + "-" + strings.ToLower(rand.Text()[:5])
	}
	return nil
}

// Read no file contents from the working tree for the export. Even a
// status check can run a clean filter, so skip it if one is configured.
func dirty(ctx context.Context) bool {
	git := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
		return cmd
	}
	var exit *exec.ExitError
	if err := git("config", "--get-regexp", "^filter\\.").Run(); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return true
	}
	var changed dirtyFlag
	cmd := git("status", "--porcelain", "--ignore-submodules=all")
	cmd.Stdout = &changed
	return cmd.Run() != nil || bool(changed)
}

type dirtyFlag bool

func (d *dirtyFlag) Write(p []byte) (int, error) { *d = true; return len(p), nil }

func (c command) send(ctx context.Context, paths config.Paths, cfg *config.Config, store *queue.Store, folder string, out io.Writer) error {
	if c.action == "review" && dirty(ctx) {
		fmt.Fprintln(out, "Uncommitted changes are not included.")
	}
	job := c
	job.action = "add"
	if err := job.job(ctx, paths, cfg, store, folder, out); err != nil {
		return err
	}
	fmt.Fprintln(out, c.name)
	if !c.wait {
		return nil
	}
	job.action = "wait"
	return job.job(ctx, paths, cfg, store, folder, out)
}
