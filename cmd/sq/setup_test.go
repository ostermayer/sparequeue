package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/transport"
)

func TestSetupAndModelArgParsing(t *testing.T) {
	good := [][]string{
		{"setup"},
		{"setup", "--yes"},
		{"models"},
		{"models", "remove", "qwen-7b"},
		{"models", "remove", "qwen-7b", "--yes"},
		{"model", "qwen-7b"},
		{"model", "org/repo:Q4_K_M", "--yes"},
		{"model", "github:org/repo"},
	}
	for _, args := range good {
		if _, err := parse(args); err != nil {
			t.Fatalf("parse(%v) failed: %v", args, err)
		}
	}
	bad := [][]string{
		{"setup", "--bad"},
		{"models", "bad"},
		{"models", "remove"},
		{"models", "remove", "--yes"},
		{"model"},
		{"model", "--yes"},
	}
	for _, args := range bad {
		if _, err := parse(args); err == nil {
			t.Fatalf("parse(%v) should fail", args)
		}
	}
}

func TestSetupYesReadyAndNeverRunsSudo(t *testing.T) {
	state := t.TempDir()
	llamaDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(llamaDir, "llama-server"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "bwrap"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", "")

	cfg := &config.Config{Worker: &config.Worker{LlamaFolder: llamaDir}}
	var out bytes.Buffer
	if err := (command{action: "setup", yes: true}).runSetup(t.Context(), config.Paths{State: state}, cfg, &out); err != nil {
		t.Fatalf("expected ready setup, got err=%v out=%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Everything is ready.") {
		t.Fatalf("expected ready message, got %q", out.String())
	}

	if runtime.GOOS == "linux" {
		// Remove bwrap from PATH: --yes must print the command, never run sudo, and exit non-zero.
		t.Setenv("PATH", t.TempDir())
		out.Reset()
		err := (command{action: "setup", yes: true}).runSetup(t.Context(), config.Paths{State: state}, cfg, &out)
		if err == nil {
			t.Fatalf("expected non-zero error when bwrap is missing under --yes, out=%s", out.String())
		}
		if !strings.Contains(out.String(), "Bubblewrap") {
			t.Fatalf("expected Bubblewrap instruction, got %q", out.String())
		}
	}
}

func TestModelsRemoveRequiresConfirmNonInteractive(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Worker{ModelFolder: dir}
	var out bytes.Buffer
	err := (command{action: "models", sub: "remove", name: "demo"}).runModels(t.Context(), config.Paths{State: dir}, cfg, &out)
	if err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatalf("expected --yes confirmation error, got %v", err)
	}
}

func TestProgressPrinterTerminalAndNonTerminal(t *testing.T) {
	// Non-terminal: one line per 10% step plus phase change.
	var nonTTY bytes.Buffer
	pp := &progressPrinter{out: &nonTTY, isTTY: false, width: 80, lastStep: -1}
	for pct := 0; pct <= 100; pct += 2 {
		pp.update(setup.Progress{Active: true, Phase: "model", Detail: "qwen.gguf", Done: int64(pct * 1000), Total: 100000})
	}
	pp.update(setup.Progress{Active: true, Phase: "testing", Detail: "qwen"})
	pp.finish()
	lines := strings.Split(strings.TrimSpace(nonTTY.String()), "\n")
	if len(lines) != 12 {
		t.Fatalf("expected 11 (0..100%% by 10%%) + 1 testing line = 12 lines, got %d:\n%s", len(lines), nonTTY.String())
	}

	// Terminal (80 cols, NO_COLOR): updates one line in place using \r, never emits ANSI escapes, fits <= 79 cols.
	var ttyBuf bytes.Buffer
	tpp := &progressPrinter{out: &ttyBuf, isTTY: true, width: 80, lastStep: -1}
	tpp.update(setup.Progress{Active: true, Phase: "model", Detail: strings.Repeat("long-model-name-", 6), Done: 10 << 20, Total: 100 << 20, Speed: 5 << 20})
	tpp.update(setup.Progress{Active: true, Phase: "model", Detail: "short", Done: 50 << 20, Total: 100 << 20})
	tpp.update(setup.Progress{Active: true, Phase: "testing", Detail: "short"})
	tpp.finish()
	raw := ttyBuf.String()
	if strings.Contains(raw, "\x1b") {
		t.Fatalf("TTY progress should not emit ANSI color escapes: %q", raw)
	}
	if !strings.Contains(raw, "\r") || strings.Count(raw, "\n") != 2 {
		t.Fatalf("expected \\r updates and 2 newlines (phase switch + finish), got %q", raw)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\n", "\r"), "\r") {
		if text.Width(seg) > 79 {
			t.Fatalf("segment exceeds 79 cols (%d): %q", text.Width(seg), seg)
		}
	}
}

func TestWaitReasonNetworkAndUFWHelpers(t *testing.T) {
	// waitReason covers all waiting causes.
	j := queue.Job{Name: "j1", Phase: queue.Waiting}
	if got := waitReason(j, nil, transport.ErrNotRunning); !strings.Contains(got, "hub is stopped") {
		t.Fatalf("stopped hub: %q", got)
	}
	if got := waitReason(j, []hub.Machine{{Name: "w1", State: llm.Gone}}, nil); !strings.Contains(got, "no machine is online") {
		t.Fatalf("none online: %q", got)
	}
	if got := waitReason(j, []hub.Machine{{Name: "w1", State: llm.Loading}}, nil); !strings.Contains(got, "loading on w1") {
		t.Fatalf("loading: %q", got)
	}
	if got := waitReason(j, []hub.Machine{{Name: "w1", State: llm.Working}}, nil); !strings.Contains(got, "all machines are busy") {
		t.Fatalf("busy: %q", got)
	}
	if got := waitReason(queue.Job{Name: "j1", Phase: queue.Waiting, Wanted: "m2"}, []hub.Machine{{Name: "w1", State: llm.Available, Model: "m1"}}, nil); !strings.Contains(got, "has model m2") {
		t.Fatalf("wrong model: %q", got)
	}
	if got := waitReason(queue.Job{Name: "j1", Phase: queue.Waiting, MinContext: 65536}, []hub.Machine{{Name: "w1", State: llm.Available, Model: "m1", Context: 32768}}, nil); !strings.Contains(got, "enough context") {
		t.Fatalf("small context: %q", got)
	}
	if got := waitReason(j, []hub.Machine{{Name: "w1", State: llm.Working, Model: "m1", Jobs: []hub.Running{{Name: "j1"}}}}, nil); !strings.Contains(got, "Running on w1") {
		t.Fatalf("running: %q", got)
	}

	// IPv4 preferred over IPv6; IPv6 kept only if no IPv4 exists; one line per interface.
	nets := preferNetworkChoices([]pool.Network{
		{Address: "100.64.0.1:7429", Interface: "tailscale0", VPN: true},
		{Address: "192.168.1.5:7429", Interface: "eth0"},
		{Address: "[fd7a::1]:7429", Interface: "tailscale0", VPN: true},
	})
	if len(nets) != 2 || nets[0].Interface != "tailscale0" || nets[1].Interface != "eth0" {
		t.Fatalf("preferNetworkChoices IPv4: %+v", nets)
	}
	v6Only := preferNetworkChoices([]pool.Network{{Address: "[fd7a::1]:7429", Interface: "tailscale0", VPN: true}})
	if len(v6Only) != 1 {
		t.Fatalf("preferNetworkChoices IPv6 fallback: %+v", v6Only)
	}

	// UFW detection distinguishes not installed, disabled, enabled, unreadable.
	notFound := func(string) (string, error) { return "", errors.New("not found") }
	found := func(string) (string, error) { return "/usr/sbin/ufw", nil }
	if detectUFW(notFound, func(string) ([]byte, error) { return []byte("ENABLED=yes\n"), nil }) != ufwOff {
		t.Fatal("ufw not installed should be off")
	}
	if detectUFW(found, func(string) ([]byte, error) { return []byte("ENABLED=no\n"), nil }) != ufwOff {
		t.Fatal("ufw disabled should be off")
	}
	if detectUFW(found, func(string) ([]byte, error) { return []byte("ENABLED=yes\n"), nil }) != ufwOn {
		t.Fatal("ufw enabled should be on")
	}
	if detectUFW(found, func(string) ([]byte, error) { return nil, os.ErrPermission }) != ufwUnreadable {
		t.Fatal("unreadable ufw.conf should be ufwUnreadable")
	}
}
