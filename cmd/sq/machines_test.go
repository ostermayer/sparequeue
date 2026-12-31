package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestMachinesCommandAndArgs(t *testing.T) {
	if _, err := parse([]string{"machines"}); err != nil {
		t.Fatalf("parse machines: %v", err)
	}
	if c, err := parse([]string{"machines", "first", "fast-mac"}); err != nil || c.sub != "first" || c.name != "fast-mac" {
		t.Fatalf("parse machines first: %+v %v", c, err)
	}
	if c, err := parse([]string{"ask", "--on", "fast-mac", "hello"}); err != nil || c.workerName != "fast-mac" {
		t.Fatalf("parse ask --on: %+v %v", c, err)
	}
	if c, err := parse([]string{"review", "--on", "fast-mac", "check"}); err != nil || c.workerName != "fast-mac" {
		t.Fatalf("parse review --on: %+v %v", c, err)
	}
	if c, err := parse([]string{"add", "--kind", "task", "--on", "fast-mac", "j1", "-"}); err != nil || c.workerName != "fast-mac" {
		t.Fatalf("parse add --on: %+v %v", c, err)
	}
	for _, bad := range [][]string{{"machines", "bad"}, {"machines", "first"}, {"machines", "first", "a/b"}} {
		if _, err := parse(bad); err == nil {
			t.Fatalf("parse(%v) should fail", bad)
		}
	}

	dir := t.TempDir()
	p := config.Paths{State: dir, Run: filepath.Join(dir, "run")}
	cfg := &config.Config{Hub: &config.Hub{Workers: []config.Machine{{Name: "slow-1", Slots: 1}, {Name: "fast-1", Slots: 1}}}}

	var out bytes.Buffer
	if err := checkTargetMachine(t.Context(), p, cfg, "unknown-box", "", &out); err == nil {
		t.Fatal("expected unknown machine error")
	}
	if err := checkTargetMachine(t.Context(), p, cfg, "fast-1", "", &out); err != nil {
		t.Fatalf("expected known machine to pass: %v", err)
	}

	if err := (command{action: "machines", sub: "first", name: "fast-1"}).runMachines(t.Context(), p, cfg, &out); err != nil {
		t.Fatalf("runMachines first: %v", err)
	}
	got := strings.TrimSpace(out.String())
	if !strings.HasPrefix(got, "1  fast-1\n2  slow-1") {
		t.Fatalf("unexpected order output:\n%s", got)
	}

	out.Reset()
	if err := (command{action: "machines"}).runMachines(t.Context(), p, cfg, &out); err != nil {
		t.Fatalf("runMachines list: %v", err)
	}
	if !strings.HasPrefix(strings.TrimSpace(out.String()), "1  fast-1\n2  slow-1") {
		t.Fatalf("order did not persist:\n%s", out.String())
	}
}
