package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/text"
)

func TestSimpleHelp(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}} {
		var out bytes.Buffer
		if code := run(t.Context(), args, &out, &out); code != 0 {
			t.Errorf("no help: %s", out.String())
			continue
		}
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) > 23 {
			t.Error("help is too long", len(lines))
		}
		for _, line := range lines {
			if len([]rune(line)) > 80 {
				t.Error(line)
			}
		}
		for _, want := range []string{"Set Up", "Send Work", "See Results", "This Computer", "More", "sq invite", "sq join", "sq review"} {
			if !strings.Contains(out.String(), want) {
				t.Error("help omits", want)
			}
		}
	}
	for _, name := range strings.Fields("invite join workers review ask list ls show wait mark retry remove add model models ui hub worker start stop pause resume status leave login accept kinds watch desktop tray power help version") {
		var out bytes.Buffer
		if code := run(t.Context(), []string{"help", name}, &out, &out); code != 0 || !strings.Contains(out.String(), "sq ") {
			t.Error(name, out.String())
		}
	}
	var out bytes.Buffer
	if run(t.Context(), []string{"reveiw"}, io.Discard, &out) != 2 || !strings.Contains(out.String(), "sq review") {
		t.Error(out.String())
	}
}

func TestSimpleCommands(t *testing.T) {
	for _, args := range []string{"invite", "invite worker-1", "join", "join -", "workers", "workers remove one --yes", "workers models one local", "hub run", "worker run", "ls", "show", "show --json", "review --wait --name job --model local --rev HEAD --file task.md", "ask hello --wait", "start", "stop", "pause", "resume", "status"} {
		if _, err := parse(strings.Fields(args)); err != nil {
			t.Error(args, err)
		}
	}
	for _, args := range []string{"hub invite", "hub workers", "hub remove one", "hub models one", "workers remove", "workers remove one --force", "review", "ask --rev HEAD x", "review --file a hello", "review --name a --name b x", "review --rev -x y"} {
		if _, err := parse(strings.Fields(args)); err == nil {
			t.Error("accepted", args)
		}
	}
}

func TestNoInviteArgument(t *testing.T) {
	var out bytes.Buffer
	if run(context.Background(), []string{"join", "sq1.secret"}, io.Discard, &out) != 2 || strings.Contains(out.String(), "secret") || !strings.Contains(text.Line(out.String()), "sq join") {
		t.Error(out.String())
	}
}

func TestNotConfigured(t *testing.T) {
	desktopHome(t)
	for _, args := range [][]string{{"status"}, {"start"}, {"pause"}, {"resume"}, {"join"}, {"workers", "remove", "one"}} {
		var out bytes.Buffer
		code := run(t.Context(), args, &out, &out)
		if (code == 0) != (args[0] == "status") || !strings.Contains(out.String(), "sq ") {
			t.Error(args, code, out.String())
		}
	}
}

func TestSimpleNextStep(t *testing.T) {
	desktopHome(t)
	for _, args := range [][]string{{"review", "--bad"}, {"workers", "models"}, {"join", "--sq1.secret"}, {"add"}, {"mark", "bad!"}, {"worker", "status"}, {"model"}, {"ask", "test"}, {"show", "--bad"}} {
		var out bytes.Buffer
		if run(t.Context(), args, &out, &out) == 0 || !strings.Contains(out.String(), "sq ") || strings.Contains(out.String(), "secret") {
			t.Error(args, out.String())
		}
	}
}
