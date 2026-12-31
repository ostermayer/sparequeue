package worker

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestSetupIsPrivate(t *testing.T) {
	p := newProxy("test", 1)
	p.set(llm.Available, "")
	for _, path := range []string{"/setup", "/setup/cancel", "/models/remove"} {
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader("{}")))
		if rec.Code != 404 {
			t.Fatal(path, rec.Code)
		}
	}
	c := control{ctx: t.Context()}
	ctx, cancel := context.WithCancel(t.Context())
	c.cancelSetup = cancel
	if c.idle(time.Now()) {
		t.Fatal("idle while installing")
	}
	c.lockChange()
	_, err := c.action(ctx, "/setup/cancel", nil)
	c.mu.Unlock()
	if err != nil || ctx.Err() == nil {
		t.Fatal("cancel", err)
	}
}

func TestSetupRejectsCustomLlamaAndUntrackedRemove(t *testing.T) {
	dir := t.TempDir()
	custom := t.TempDir()
	c := control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  config.Paths{State: dir},
			Config: config.Worker{LlamaFolder: custom, ModelFolder: dir},
		},
	}
	if err := c.startSetup(setup.Request{Server: true}); err == nil {
		t.Fatal("expected custom llama_folder to block managed server setup")
	}
	if err := c.startSetup(setup.Request{}); err == nil {
		t.Fatal("expected empty setup request to fail")
	}
	if err := c.startSetup(setup.Request{Server: true, ID: "org/repo"}); err == nil {
		t.Fatal("expected ambiguous setup request to fail")
	}
	if err := os.WriteFile(filepath.Join(dir, "local.gguf"), []byte("GGUF"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.removeModel("local"); err == nil {
		t.Fatal("expected removeModel to refuse non-SpareQueue model file")
	}
	c.setup = &setup.Progress{Active: true, Phase: "model", Detail: "qwen", Done: 5, Total: 10}
	st := c.status()
	if st.Setup == nil || !st.Setup.Active || st.Setup.Detail != "qwen" {
		t.Fatalf("unexpected setup status clone: %+v", st.Setup)
	}
	st.Setup.Detail = "mutated"
	if c.setup.Detail != "qwen" {
		t.Fatal("status() must return a copy of setup progress")
	}
}

func TestVRAMReadersAndSlowFit(t *testing.T) {
	drm := t.TempDir()
	dev := filepath.Join(drm, "card1", "device")
	if err := os.MkdirAll(dev, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dev, "mem_info_vram_total"), []byte("8589934592\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readAMDVram(drm); got != 8<<30 {
		t.Fatalf("readAMDVram = %d, want %d", got, 8<<30)
	}
	if got := parseNvidiaSmi("8192\n24576\n"); got != 24<<30 {
		t.Fatalf("parseNvidiaSmi = %d, want %d", got, 24<<30)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "small.gguf"), make([]byte, 100), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "medium.gguf"), make([]byte, 300), 0600); err != nil {
		t.Fatal(err)
	}
	list := modelsWithVRAM(config.Worker{ModelFolder: dir}, 500, 200)
	got := map[string]Model{}
	for _, m := range list {
		got[m.Name] = m
	}
	if !got["small"].Fits || got["small"].Slow {
		t.Fatalf("small should fit fast: %+v", got["small"])
	}
	if !got["medium"].Fits || !got["medium"].Slow {
		t.Fatalf("medium should be fits+slow: %+v", got["medium"])
	}
}

func TestActivateDownloadedModelKeepsOldOnFailure(t *testing.T) {
	dir := t.TempDir()
	llama := filepath.Join(dir, "llama")
	modelsDir := filepath.Join(dir, "models")
	if err := os.MkdirAll(llama, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(modelsDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(llama, "llama-server"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(modelsDir, "old.gguf")
	newPath := filepath.Join(modelsDir, "new.gguf")
	_ = os.WriteFile(oldPath, []byte("GGUFold"), 0600)
	_ = os.WriteFile(newPath, []byte("GGUFnew"), 0600)
	cfgPath := filepath.Join(dir, "config.json")
	paths := config.Paths{Config: cfgPath, State: dir, Run: dir}

	c := control{
		ctx: t.Context(),
		worker: Worker{
			Paths: paths,
			Config: config.Worker{
				Name: "w1", PoolOnly: true, Slots: 1, Context: 4096,
				LlamaFolder: llama, ModelFolder: modelsDir, Model: oldPath,
			},
		},
	}
	if err := c.save(c.worker.Config); err != nil {
		t.Fatal(err)
	}
	// Failing tool call test keeps old.gguf in memory and config.json, while new.gguf remains on disk.
	toolFail, _, err := c.activateDownloadedModel(t.Context(), modelsDir, newPath, oldPath, paths, dir, func(context.Context, Worker, func(string)) error {
		return ErrNoToolCall
	})
	if err == nil || !toolFail {
		t.Fatalf("expected toolFail error, got toolFail=%v err=%v", toolFail, err)
	}
	if c.worker.Config.Model != oldPath {
		t.Fatalf("expected old model kept, got %s", c.worker.Config.Model)
	}
	loaded, err := config.Load(cfgPath)
	if err != nil || loaded.Worker == nil || loaded.Worker.Model != oldPath {
		t.Fatalf("config.json model changed on failure: %+v %v", loaded, err)
	}
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("downloaded file should remain for sq models: %v", err)
	}
	// Passing test switches to new.gguf.
	toolFail, _, err = c.activateDownloadedModel(t.Context(), modelsDir, newPath, oldPath, paths, dir, func(context.Context, Worker, func(string)) error {
		return nil
	})
	if err != nil || toolFail || c.worker.Config.Model != newPath {
		t.Fatalf("expected switch on pass, got toolFail=%v err=%v model=%s", toolFail, err, c.worker.Config.Model)
	}
}
