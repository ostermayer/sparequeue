package worker

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func (c *control) testPhase(msg string) {
	c.updateSetup(func(p *setup.Progress) { p.Phase = "testing"; p.Detail = msg })
}

func sameModelOrEmpty(a, b string) bool {
	if a == "" && b == "" {
		return true
	}
	return sameModelPath(a, b)
}

func (c *control) shouldSkipActivate(startModel string) bool {
	if !sameModelOrEmpty(c.worker.Config.Model, startModel) {
		return true
	}
	return c.proxy != nil && (c.proxy.hasJobs() || c.proxy.activeRequests() > 0)
}

func (c *control) markSkippedActivate(installed string) {
	if c.setup != nil {
		c.setup.SkippedActivate = true
		c.setup.Detail = fmt.Sprintf("Model ready. Select it with sq model %s.", ModelName(installed))
	}
}

type activateModelOpts struct {
	folder     string
	modelPath  string
	startModel string
	skipCheck  bool
	paths      config.Paths
	home       string
	runTest    func(context.Context, Worker, func(string)) error
}

func (c *control) activateDownloadedModel(ctx context.Context, folder, installed, startModel string, paths config.Paths, home string, runTest func(context.Context, Worker, func(string)) error) (toolFail, llamaFail bool, err error) {
	return c.activateModel(ctx, activateModelOpts{
		folder: folder, modelPath: installed, startModel: startModel, skipCheck: true,
		paths: paths, home: home, runTest: runTest,
	})
}

// activateModel tests and activates either a downloaded model or an existing local model.
func (c *control) activateModel(ctx context.Context, opts activateModelOpts) (toolFail, llamaFail bool, err error) {
	if err := c.lockChangeCtx(ctx); err != nil {
		return false, false, err
	}
	if opts.skipCheck && c.shouldSkipActivate(opts.startModel) {
		c.markSkippedActivate(opts.modelPath)
		c.mu.Unlock()
		return false, false, nil
	}
	working := c.proxy != nil && (c.proxy.hasJobs() || c.proxy.activeRequests() > 0)
	if !opts.skipCheck && working && sameModelPath(c.worker.Config.Model, opts.modelPath) {
		c.mu.Unlock()
		return false, false, nil
	}
	testCfg := c.worker.Config
	if opts.folder != "" {
		testCfg.ModelFolder = opts.folder
	}
	testCfg.Model = opts.modelPath
	resolvedLlama, foundLlama := resolveLlamaDir(testCfg, opts.paths.State)
	if resolvedLlama != testCfg.LlamaFolder {
		testCfg.LlamaFolder, testCfg.LlamaFolderFound = resolvedLlama, foundLlama
	}
	runSandbox := canRunSandboxTest(testCfg, opts.paths.State)
	if runSandbox {
		c.setupModel = opts.modelPath
		c.startTest("Testing sandbox")
	}
	c.mu.Unlock()

	tested := false
	if runSandbox {
		w := Worker{Config: testCfg, Paths: opts.paths, Home: opts.home, Out: io.Discard, PowerSettings: c.currentPowerSettings}
		if terr := opts.runTest(ctx, w, c.testPhase); terr != nil {
			c.mu.Lock()
			c.setupModel = ""
			c.mu.Unlock()
			if errors.Is(terr, ErrNoToolCall) {
				return true, false, errors.New("this model could not call tools in the sandbox test; choose another model")
			}
			return false, foundLlama, terr
		}
		tested = true
	}

	if err := c.lockChangeCtx(ctx); err != nil {
		c.mu.Lock()
		c.setupModel = ""
		c.mu.Unlock()
		return false, false, err
	}
	if opts.skipCheck && c.shouldSkipActivate(opts.startModel) {
		c.markSkippedActivate(opts.modelPath)
		c.setupModel = ""
		c.mu.Unlock()
		return false, false, nil
	}
	next := c.worker.Config
	if opts.folder != "" {
		next.ModelFolder = opts.folder
	}
	next.Model = opts.modelPath
	if foundLlama && resolvedLlama != "" {
		next.LlamaFolder, next.LlamaFolderFound = resolvedLlama, true
	}
	err = c.save(next)
	if err == nil {
		if c.setup != nil {
			c.setup.Untested = !tested
		}
		c.stopProxy()
	}
	c.setupModel = ""
	c.mu.Unlock()
	if err != nil {
		return false, false, err
	}
	if tested && setup.Managed(opts.paths.State, next.LlamaFolder) {
		setup.PruneOldServers(opts.paths.State, next.LlamaFolder)
	}
	return false, false, nil
}

// finishServerSetup reads the current config under lockChangeCtx after download, guards
// the tested model via setupModel, skips testing if no model is selected, and saves.
func (c *control) finishServerSetup(ctx context.Context, dir string, paths config.Paths, home string, runTest func(context.Context, Worker, func(string)) error) (bool, error) {
	if err := c.lockChangeCtx(ctx); err != nil {
		return false, err
	}
	testCfg := c.worker.Config
	testCfg.LlamaFolder = dir
	testCfg.LlamaFolderFound = false
	runSandbox := testCfg.Model != "" && canRunSandboxTest(testCfg, paths.State)
	if runSandbox {
		c.setupModel = testCfg.Model
		c.startTest("Testing sandbox")
	}
	c.mu.Unlock()

	tested := false
	if runSandbox {
		w := Worker{Config: testCfg, Paths: paths, Home: home, Out: io.Discard, PowerSettings: c.currentPowerSettings}
		if terr := runTest(ctx, w, c.testPhase); terr != nil {
			c.mu.Lock()
			c.setupModel = ""
			c.mu.Unlock()
			return false, terr
		}
		tested = true
	}

	if err := c.lockChangeCtx(ctx); err != nil {
		c.mu.Lock()
		c.setupModel = ""
		c.mu.Unlock()
		return false, err
	}
	c.setupModel = ""
	next := c.worker.Config
	next.LlamaFolder = dir
	next.LlamaFolderFound = false
	err := c.save(next)
	if err == nil {
		c.stopProxy()
	}
	c.mu.Unlock()
	if err != nil {
		return false, err
	}
	if tested {
		setup.PruneOldServers(paths.State, dir)
	}
	return tested, nil
}
