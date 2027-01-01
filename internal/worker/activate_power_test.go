package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

// realTempDir returns a temporary folder without links in its path. On macOS /tmp is a link.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writeFakeServerInBin(t *testing.T) string {
	t.Helper()
	binDir := filepath.Join(realTempDir(t), "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	srv := filepath.Join(binDir, "llama-server")
	if err := os.WriteFile(srv, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return binDir
}

func TestActivateDownloadedModelSavesFoundServerAndReportsLlamaFail(t *testing.T) {
	binDir := writeFakeServerInBin(t)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	modelsDir := filepath.Join(stateDir, "models")
	if err := os.MkdirAll(modelsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	modelPath := filepath.Join(modelsDir, "demo.gguf")
	if err := os.WriteFile(modelPath, []byte("GGUFxxxx"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths := config.Paths{Config: filepath.Join(base, "config.json"), State: stateDir, Run: filepath.Join(base, "run")}

	// Case A: found server passes -> LlamaFolder and LlamaFolderFound are saved.
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  paths,
			Config: config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: filepath.Join(stateDir, "llama")},
		},
		setup: &setup.Progress{Active: true, Phase: "model"},
	}
	toolFail, llamaFail, err := c.activateDownloadedModel(t.Context(), modelsDir, modelPath, "", paths, base, func(context.Context, Worker, func(string)) error {
		return nil
	})
	if err != nil || toolFail || llamaFail {
		t.Fatalf("Case A: toolFail=%t llamaFail=%t err=%v", toolFail, llamaFail, err)
	}
	if c.worker.Config.LlamaFolder != binDir || !c.worker.Config.LlamaFolderFound {
		t.Fatalf("found server not saved: LlamaFolder=%q LlamaFolderFound=%t (want %q, true)", c.worker.Config.LlamaFolder, c.worker.Config.LlamaFolderFound, binDir)
	}

	// Case B: found server fails sandbox test -> reports llamaFail=true.
	c2 := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  paths,
			Config: config.Worker{Name: "w1", PoolOnly: true, LlamaFolder: filepath.Join(stateDir, "llama")},
		},
		setup: &setup.Progress{Active: true, Phase: "model"},
	}
	toolFail, llamaFail, err = c2.activateDownloadedModel(t.Context(), modelsDir, modelPath, "", paths, base, func(context.Context, Worker, func(string)) error {
		return errors.New("server crashed")
	})
	if err == nil || toolFail || !llamaFail {
		t.Fatalf("Case B: toolFail=%t llamaFail=%t err=%v; want llamaFail=true", toolFail, llamaFail, err)
	}
}

func TestSetupStepsForCountsFailedFoundServerAsMissing(t *testing.T) {
	if _, err := setup.SystemBuild(); err != nil {
		t.Skip("no SystemBuild on this platform")
	}
	binDir := writeFakeServerInBin(t)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	stateDir := t.TempDir()
	cfg := config.Worker{Name: "w1", LlamaFolder: filepath.Join(stateDir, "llama")}

	// Before failure, found server satisfies llama.cpp requirement.
	steps := setupStepsFor(cfg, stateDir, nil)
	if slices.Contains(steps, "Install llama.cpp with sq setup.") {
		t.Fatalf("healthy found server unexpectedly counted as missing: %v", steps)
	}
	// After found server fails test, setupStepsFor must count llama.cpp as missing.
	if err := setup.NoteServerTest(stateDir, binDir, false); err != nil {
		t.Fatal(err)
	}
	steps = setupStepsFor(cfg, stateDir, nil)
	if !slices.Contains(steps, "Install llama.cpp with sq setup.") {
		t.Fatalf("failed found server not counted as missing: %v", steps)
	}
}

func TestPowerSampleRecoversWhenHardLimitClearsOnBattery(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

	// 1. OnBattery="continue": unknown (-1) pauses; <=min (40) stays paused; 85 resumes.
	var p policy
	p.Settings = config.Power{OnBattery: "continue", OnPower: "resume", StartOnBattery: "yes", MinBattery: 40, AskSeconds: 60}
	p.start(now, Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	if p.waiting {
		t.Fatal("should not wait at 85% with StartOnBattery=yes")
	}
	p.sample(now.Add(time.Second), Supply{HasBattery: true, OnBattery: true, Percent: -1}, true)
	if !p.waiting {
		t.Fatal("unknown battery did not pause")
	}
	p.sample(now.Add(2*time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 40}, true)
	if !p.waiting {
		t.Fatal("resumed while at min_battery (40%)")
	}
	p.sample(now.Add(3*time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	if p.waiting {
		t.Fatal("did not resume when hard limit cleared on battery (85%) with OnBattery=continue")
	}

	// 2. OnBattery="ask": unknown (-1) pauses; <=min stays paused without question; 85 asks.
	var pAsk policy
	pAsk.Settings = config.Power{OnBattery: "ask", OnPower: "resume", StartOnBattery: "yes", MinBattery: 40, AskSeconds: 60}
	pAsk.start(now, Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	pAsk.sample(now.Add(time.Second), Supply{HasBattery: true, OnBattery: true, Percent: -1}, true)
	pAsk.sample(now.Add(2*time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 35}, true)
	if !pAsk.waiting || pAsk.Question != nil {
		t.Fatalf("at 35%%: waiting=%t question=%+v", pAsk.waiting, pAsk.Question)
	}
	pAsk.sample(now.Add(3*time.Second), Supply{HasBattery: true, OnBattery: true, Percent: 85}, true)
	if !pAsk.waiting || pAsk.Question == nil {
		t.Fatalf("at 85%% with OnBattery=ask should ask: waiting=%t question=%+v", pAsk.waiting, pAsk.Question)
	}
}
