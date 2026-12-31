package worker

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func setupControlTestEnv(t *testing.T) (dir, llamaDir, modelPath string, paths config.Paths) {
	t.Helper()
	dir = t.TempDir()
	llamaDir = filepath.Join(dir, "llama")
	if err := os.MkdirAll(llamaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(llamaDir, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	modelPath = filepath.Join(dir, "m.gguf")
	if err := os.WriteFile(modelPath, []byte("GGUF1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths = config.Paths{State: dir, Config: filepath.Join(dir, "config.json")}
	return dir, llamaDir, modelPath, paths
}

func startBlockedSetupTest(c *control, folder, installed string, paths config.Paths) (inTest <-chan struct{}, done <-chan struct{}) {
	started := make(chan struct{})
	sCtx, sCancel := context.WithCancel(c.ctx)
	sDone := make(chan struct{})
	c.mu.Lock()
	c.cancelSetup = sCancel
	c.setupDone = sDone
	c.setup = &setup.Progress{Active: true, Phase: "model", Detail: "m"}
	c.mu.Unlock()
	go func() {
		var finalErr error
		defer func() {
			c.mu.Lock()
			c.cancelSetup = nil
			if c.setupDone == sDone {
				c.setupDone = nil
			}
			if c.setup != nil {
				c.setup.Active = false
				if finalErr != nil || sCtx.Err() != nil {
					c.setup.Phase = "cancelled"
				}
			}
			c.mu.Unlock()
			close(sDone)
		}()
		_, _, finalErr = c.activateDownloadedModel(sCtx, folder, installed, c.worker.Config.Model, paths, paths.State, func(ctx context.Context, _ Worker, _ func(string)) error {
			close(started)
			<-ctx.Done()
			// Return nil right after cancel to exercise the shutdown deadlock window.
			return nil
		})
	}()
	return started, sDone
}

func TestInactiveStopAndRemoveModelDoNotDeadlock(t *testing.T) {
	t.Run("inactive", func(t *testing.T) {
		dir, llamaDir, modelPath, paths := setupControlTestEnv(t)
		c := &control{
			ctx:    t.Context(),
			worker: Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir}},
		}
		started, _ := startBlockedSetupTest(c, dir, modelPath, paths)
		<-started
		finished := make(chan struct{})
		go func() {
			c.lockChange()
			c.inactive()
			c.mu.Unlock()
			close(finished)
		}()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("deadlock: inactive() blocked waiting for setupDone")
		}
		if c.worker.Config.Model != "" {
			t.Fatalf("cancelled setup still saved model %q", c.worker.Config.Model)
		}
	})

	t.Run("stop", func(t *testing.T) {
		dir, llamaDir, modelPath, paths := setupControlTestEnv(t)
		ctx, cancel := context.WithCancel(t.Context())
		c := &control{
			ctx:    ctx,
			stop:   cancel,
			worker: Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir}},
		}
		started, _ := startBlockedSetupTest(c, dir, modelPath, paths)
		<-started
		finished := make(chan struct{})
		go func() {
			cancel()
			c.lockChange()
			c.inactive()
			sDone := c.setupDone
			c.mu.Unlock()
			if sDone != nil {
				<-sDone
			}
			close(finished)
		}()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("deadlock: sq stop shutdown blocked waiting for setupDone")
		}
		if c.worker.Config.Model != "" {
			t.Fatalf("cancelled setup still saved model %q", c.worker.Config.Model)
		}
	})

	t.Run("remove_selected_model", func(t *testing.T) {
		dir, llamaDir, newModel, paths := setupControlTestEnv(t)
		oldModel := filepath.Join(dir, "old.gguf")
		data := []byte("GGUF-old-model")
		if err := os.WriteFile(oldModel, data, 0o600); err != nil {
			t.Fatal(err)
		}
		dlDir := filepath.Join(dir, ".sparequeue-downloads")
		if err := os.MkdirAll(dlDir, 0o700); err != nil {
			t.Fatal(err)
		}
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		rec := fmt.Sprintf(`{"name":"old.gguf","size":%d,"sha256":%q}`, len(data), sum)
		if err := os.WriteFile(filepath.Join(dlDir, "old.gguf.receipt"), []byte(rec), 0o600); err != nil {
			t.Fatal(err)
		}
		c := &control{
			ctx:    t.Context(),
			worker: Worker{Paths: paths, Config: config.Worker{LlamaFolder: llamaDir, ModelFolder: dir, Model: oldModel}},
		}
		started, _ := startBlockedSetupTest(c, dir, newModel, paths)
		<-started
		finished := make(chan error, 1)
		go func() {
			finished <- c.removeModel("old")
		}()
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("removeModel: %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("deadlock: removeModel blocked waiting for setupDone")
		}
		if c.worker.Config.Model != "" {
			t.Fatalf("expected Model cleared, got %q", c.worker.Config.Model)
		}
	})
}
