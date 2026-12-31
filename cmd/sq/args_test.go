package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
)

func TestUsageBeforeConfiguration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	for _, bad := range []string{
		"help extra", "version x",
		"watch", "watch -json",
		"watch --json x", "ui x", "hub x",
		"list --json", "worker", "worker start x",
		"worker new", "kinds x", "accept ../name",
		"retry", "remove a b", "show name --json",
		"show --json --json name", "wait name x", "add --kind task name",
		"add name -", "add --kind review name -", "add --model=a --model b name . HEAD -",
		"add --kind=task --kind=review name . HEAD b", "add --kind= name . HEAD b", "add --new k name . HEAD b",
		"add --model --kind task a -", "add n . -v -", "mark a real",
		"mark a good note more", "mark a 1.1 bad", "mark a 0.1 real",
		"mark a 1.1 real note more",
		"join sq1.secret", "join --name bad! -",
		"hub listen", "hub listen --public off", "hub invite a b", "hub workers extra", "hub remove",
	} {
		var output bytes.Buffer
		if got := run(t.Context(), strings.Fields(bad), &output, &output); got != 2 {
			t.Errorf("%q gave %d: %s", bad, got, output.String())
		}
	}
	for _, good := range []string{"help", "version", "-h", "--version", "kinds"} {
		var output bytes.Buffer
		if got := run(t.Context(), []string{good}, &output, &output); got != 0 || output.Len() == 0 {
			t.Errorf("%s: %d %s", good, got, output.String())
		}
	}
}

func TestLocalExitCodes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", root)
	t.Setenv("XDG_STATE_HOME", root)
	t.Setenv("XDG_RUNTIME_DIR", root)
	paths, err := config.DefaultPaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.Config), 0700); err != nil {
		t.Fatal(err)
	}
	brief := filepath.Join(root, "brief")
	if err := files.Write(paths.Config, []byte(`{"hub":{"workers":[{"name":"worker-1"}]}}`)); err != nil {
		t.Fatal(err)
	}
	if err := files.Write(brief, []byte("one")); err != nil {
		t.Fatal(err)
	}
	check := func(ctx context.Context, want int, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if got := run(ctx, args, &terminal{to: &out}, &terminal{to: &out}); got != want {
			t.Fatalf("%v: want %d, got %d %s", args, want, got, out.String())
		}
	}
	check(t.Context(), 0, "status")
	check(t.Context(), 1, "accept", "missing")
	check(t.Context(), 0, "add", "--kind=task", "test", brief)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	check(ctx, 130, "wait", "test")
	if err := files.Write(filepath.Join(paths.State, "jobs", "test", "state.json"), []byte(`{"phase":"failed","reason":"a limit"}`)); err != nil {
		t.Fatal(err)
	}
	check(t.Context(), 3, "wait", "test")
	check(t.Context(), 0, "show", "test")
	if err := files.Write(brief, bytes.Repeat([]byte{'x'}, queue.MaxBrief+1)); err != nil {
		t.Fatal(err)
	}
	check(t.Context(), 1, "add", "--kind", "task", "huge", brief)
	check(t.Context(), 1, "hub", "listen", "0.0.0.0:7429")
	check(t.Context(), 0, "hub", "listen", "127.0.0.1:7429")
	check(t.Context(), 0, "workers")
	check(t.Context(), 1, "workers", "remove", "missing", "--yes")
	check(t.Context(), 0, "hub", "listen", "off")
}

func TestTerminalOutput(t *testing.T) {
	bad := "\x1b[31m\x9b\u202econtrol"
	f := queue.Finding{Finding: session.Finding{File: bad, Title: bad, Evidence: bad, Details: bad, Suggestion: bad}}
	job := queue.Job{Name: "job", Reason: bad, Sessions: []queue.Session{{Model: bad, Text: bad, Note: bad, Findings: []queue.Finding{f}}}}
	for _, asJSON := range []bool{true, false} {
		var out bytes.Buffer
		if err := show(&terminal{to: &out}, job, asJSON); err != nil {
			t.Fatal(err)
		}
		if !asJSON && strings.ContainsAny(out.String(), "\x1b\u009b\u202e") || !strings.Contains(out.String(), "control") {
			t.Error("unsafe or missing output")
		}
		if asJSON && !json.Valid(out.Bytes()) {
			t.Error("invalid JSON")
		}
	}
}

func TestProductName(t *testing.T) {
	for _, arg := range []string{"help", "version"} {
		var out bytes.Buffer
		if run(t.Context(), []string{arg}, &out, &out) != 0 || !strings.HasPrefix(out.String(), "SpareQueue ") {
			t.Errorf("wrong product name in %s", arg)
		}
	}
	if !strings.Contains(help, "  sq start") {
		t.Error("usage must keep the executable name")
	}
}
