package worker

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/ostermayer/sparequeue/internal/fetch"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func (c *control) startSetup(req setup.Request) error {
	if c.cancelSetup != nil {
		return errors.New("a setup download is already running")
	}
	modes := 0
	if req.Server {
		modes++
	}
	if req.ID != "" {
		modes++
	}
	if req.Path != "" {
		modes++
	}
	if modes != 1 {
		return errors.New("choose server setup, a model ID, or a local model path")
	}
	state := c.worker.Paths.State
	cfg := c.worker.Config
	if req.Server && !setup.Managed(state, cfg.LlamaFolder) && !cfg.LlamaFolderFound {
		return errors.New("a custom llama_folder is already configured")
	}

	sCtx, cancel := context.WithCancel(c.ctx)
	done := make(chan struct{})
	c.cancelSetup = cancel
	c.setupDone = done
	now := time.Now().UTC()
	prog := &setup.Progress{Active: true, Started: now}
	switch {
	case req.Server:
		prog.Phase = "llama"
		prog.Detail = "llama.cpp " + setup.Version
	case req.Path != "":
		prog.Phase = "testing"
		prog.Detail = ModelName(req.Path)
		c.setupModel = req.Path
	default:
		prog.Phase = "model"
		prog.Detail = req.ID
		if req.Name != "" {
			prog.Detail = req.Name
		}
	}
	c.setup = prog
	go c.runSetup(sCtx, req, done)
	return nil
}

func (c *control) cancelSetupAction() {
	if c.cancelSetup != nil {
		c.cancelSetup()
	}
}

func (c *control) updateSetup(fn func(*setup.Progress)) {
	c.mu.Lock()
	if c.setup != nil {
		fn(c.setup)
	}
	c.lastAction = time.Now()
	c.mu.Unlock()
}

// startTest frees the memory for the test. The phase comes first, so that no
// request can start the worker in between.
func (c *control) startTest(detail string) {
	if c.setup != nil {
		c.setup.Phase, c.setup.Detail = "testing", detail
	}
	c.stopProxy()
}

func (c *control) testing() bool {
	return c.setup != nil && c.setup.Active && c.setup.Phase == "testing"
}

func (c *control) runSetup(ctx context.Context, req setup.Request, done chan struct{}) {
	started := time.Now()
	var finalErr error
	var toolFail, llamaFail, gated bool
	var finalDetail string

	defer func() {
		c.mu.Lock()
		c.cancelSetup = nil
		c.setupModel = ""
		if c.setupDone == done {
			c.setupDone = nil
		}
		if c.setup != nil {
			c.setup.Active = false
			if finalDetail != "" && !c.setup.SkippedActivate {
				c.setup.Detail = finalDetail
			}
			switch {
			case errors.Is(finalErr, context.Canceled) || ctx.Err() != nil:
				c.setup.Phase = "cancelled"
				c.setup.Error = "Setup cancelled."
			case finalErr != nil:
				c.setup.Phase = "error"
				c.setup.Error = finalErr.Error()
				c.setup.ToolFail = toolFail
				c.setup.LlamaFail = llamaFail
				c.setup.Gated = gated
			default:
				c.setup.Phase = "done"
				c.setup.Error = ""
			}
		}
		c.lastAction = time.Now()
		c.mu.Unlock()
		close(done)
	}()

	onProgress := func(done, total int64) {
		elapsed := time.Since(started).Seconds()
		var speed int64
		if elapsed > 0.2 {
			speed = int64(float64(done) / elapsed)
		}
		c.updateSetup(func(p *setup.Progress) {
			p.Done = done
			p.Total = total
			p.Speed = speed
		})
	}

	c.mu.Lock()
	cfg := c.worker.Config
	paths := c.worker.Paths
	home := c.worker.Home
	c.mu.Unlock()

	if req.Path != "" {
		finalDetail = ModelName(req.Path)
		toolFail, llamaFail, finalErr = c.activateExistingModel(ctx, req.Path, paths, home)
		return
	}

	if req.Server {
		dir, err := setup.InstallServer(ctx, paths.State, onProgress)
		if err != nil {
			finalErr = err
			return
		}
		finalDetail = "llama.cpp " + setup.Version
		_, finalErr = c.finishServerSetup(ctx, dir, paths, home, func(ctx context.Context, w Worker, onPhase func(string)) error {
			return w.testUnlocked(ctx, onPhase)
		})
		return
	}

	token := req.Token
	if token == "" {
		token = setup.ResolveToken(paths.State)
	}
	client := fetch.Client{Token: token}
	cat, err := setup.Lookup(ctx, client, req.ID, ModelBudget())
	if err != nil {
		if errors.Is(err, fetch.ErrGated) {
			gated = true
			finalErr = errors.New("this model is gated on Hugging Face; set HF_TOKEN or run sq model ID in a terminal")
			return
		}
		finalErr = err
		return
	}
	if len(cat.Models) == 0 && len(cat.Conversions) > 0 {
		finalErr = errors.New("no GGUF files in repo; run sq model ID in a terminal to choose a publisher")
		return
	}
	if req.Revision != "" && cat.Revision != req.Revision {
		finalErr = errors.New("repository revision changed; repeat sq model to confirm the new version")
		return
	}
	chosen, ok := pickCatalogModel(cat, req.Name)
	if !ok {
		finalErr = errors.New("no fitting model file found; run sq model ID in a terminal")
		return
	}
	if chosen.Unverified && !req.Unverified {
		finalErr = errors.New("no published SHA-256 digest; run sq model ID in a terminal to confirm")
		return
	}
	finalDetail = chosen.Name
	c.updateSetup(func(p *setup.Progress) {
		p.Detail = chosen.Name
		p.Total = chosen.Size
	})

	folder := modelFolder(cfg)
	if folder == "" {
		folder = filepath.Join(paths.State, "models")
	}
	installed, err := setup.Download(ctx, client, folder, cat, chosen, req.Unverified, onProgress)
	if err != nil {
		if errors.Is(err, fetch.ErrGated) {
			gated = true
			finalErr = errors.New("this model is gated on Hugging Face; set HF_TOKEN or run sq model ID in a terminal")
			return
		}
		finalErr = err
		return
	}
	finalDetail = ModelName(installed)

	toolFail, llamaFail, finalErr = c.activateDownloadedModel(ctx, folder, installed, cfg.Model, paths, home, func(ctx context.Context, w Worker, onPhase func(string)) error {
		return w.testUnlocked(ctx, onPhase)
	})
}
