package worker

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestCanRunSandboxTestUsesSharedServerResolverAndMarksUntested(t *testing.T) {
	// Put a fake llama-server on PATH while leaving managed STATE/llama empty.
	dir := realTempDir(t)
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "llama-server"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	stateDir := filepath.Join(dir, "state")
	modelPath := filepath.Join(stateDir, "models", "m.gguf")
	if err := os.MkdirAll(filepath.Dir(modelPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelPath, []byte("GGUF1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	wCfg := config.Worker{LlamaFolder: filepath.Join(stateDir, "llama"), ModelFolder: filepath.Dir(modelPath), Model: modelPath}
	// Shared server resolver must find llama-server on PATH just like worker startup does.
	if got, found := resolveLlamaDir(wCfg, stateDir); got != binDir || !found {
		t.Fatalf("resolveLlamaDir = (%q, %t), want (%q, true)", got, found, binDir)
	}
	if !canRunSandboxTest(wCfg, stateDir) {
		t.Fatal("canRunSandboxTest returned false even though llama-server is on PATH")
	}

	// When no server is available at all, activateDownloadedModel must mark setup.Untested = true.
	t.Setenv("PATH", t.TempDir())
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  config.Paths{State: stateDir, Config: filepath.Join(dir, "config.json")},
			Config: wCfg,
		},
		setup: &setup.Progress{Active: true, Phase: "model"},
	}
	_, _, err := c.activateDownloadedModel(t.Context(), filepath.Dir(modelPath), modelPath, wCfg.Model, c.worker.Paths, dir, nil)
	if err != nil {
		t.Fatalf("activateDownloadedModel: %v", err)
	}
	if !c.setup.Untested {
		t.Fatal("activateDownloadedModel did not set setup.Untested=true when sandbox test could not run")
	}
}

func TestLargeExternalCacheDoesNotHideOwnModels(t *testing.T) {
	dir := t.TempDir()
	extDir := filepath.Join(dir, "ext-cache")
	ownDir := filepath.Join(dir, "state", "models")
	if err := os.MkdirAll(extDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ownDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Create > discoverMaxEntries (4096) junk entries in an external cache folder.
	for i := range discoverMaxEntries + 20 {
		p := filepath.Join(extDir, fmt.Sprintf("junk-%05d.txt", i))
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ownModel := filepath.Join(ownDir, "mine.gguf")
	if err := os.WriteFile(ownModel, []byte("GGUF1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "state")
	if _, _, err := AddModelSource(stateDir, extDir); err != nil {
		t.Fatal(err)
	}
	wCfg := config.Worker{ModelFolder: ownDir, Model: ownModel}
	found := discoverModels(wCfg, stateDir, 1<<30, 0)
	sawOwn := false
	for _, m := range found {
		if m.Name == "mine" && m.Selected {
			sawOwn = true
		}
	}
	if !sawOwn {
		t.Fatalf("large external cache hid SpareQueue's own selected model: found=%+v", found)
	}
}

func TestSavedHFCacheSymlinkKeptByDiscover(t *testing.T) {
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state")
	repoDir := filepath.Join(dir, "custom-hf", "models--org--demo")
	blobDir := filepath.Join(repoDir, "blobs")
	snapDir := filepath.Join(repoDir, "snapshots", "rev1")
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	blob := filepath.Join(blobDir, "abcdef")
	if err := os.WriteFile(blob, []byte("GGUF-hf-blob"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(snapDir, "hf-demo.gguf")
	if err := os.Symlink(filepath.Join("..", "..", "blobs", "abcdef"), link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := AddModelSource(stateDir, link); err != nil {
		t.Fatalf("AddModelSource HF link: %v", err)
	}
	found := discoverModels(config.Worker{ModelFolder: filepath.Join(stateDir, "models")}, stateDir, 1<<30, 0)
	saw := false
	for _, m := range found {
		if m.Name == "hf-demo" {
			saw = true
		}
	}
	if !saw {
		t.Fatalf("discoverModels dropped explicitly saved HF cache symlink: found=%+v", found)
	}
}

func TestRemoveDownloadDoesNotStopExternalSameName(t *testing.T) {
	dir := t.TempDir()
	ownDir := filepath.Join(dir, "own")
	extDir := filepath.Join(dir, "ext")
	dlDir := filepath.Join(ownDir, ".sparequeue-downloads")
	for _, d := range []string{ownDir, extDir, dlDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ownData := []byte("GGUF-own-copy")
	ownPath := filepath.Join(ownDir, "shared.gguf")
	if err := os.WriteFile(ownPath, ownData, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := fmt.Sprintf("%x", sha256.Sum256(ownData))
	receipt := fmt.Sprintf(`{"name":"shared.gguf","size":%d,"sha256":%q}`, len(ownData), sum)
	if err := os.WriteFile(filepath.Join(dlDir, "shared.gguf.receipt"), []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
	extPath := filepath.Join(extDir, "shared.gguf")
	if err := os.WriteFile(extPath, []byte("GGUF-external-copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &control{
		ctx: t.Context(),
		worker: Worker{
			Paths:  config.Paths{State: dir, Config: filepath.Join(dir, "config.json")},
			Config: config.Worker{ModelFolder: ownDir, Model: extPath},
		},
		proxy:      newProxy("shared", 1),
		disconnect: func() { t.Error("removing downloaded copy stopped unrelated external model") },
		linkDone:   make(chan struct{}),
	}
	if err := c.removeModel("shared"); err != nil {
		t.Fatalf("removeModel: %v", err)
	}
	if c.worker.Config.Model != extPath || c.proxy == nil {
		t.Fatalf("removing downloaded copy cleared or stopped external model: model=%q proxy=%v", c.worker.Config.Model, c.proxy)
	}
}
