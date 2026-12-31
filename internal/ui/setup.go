package ui

import (
	"context"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const maxModelInputBytes = 256

// SetupController is an optional interface implemented by Local for dependency and model downloads.
type SetupController interface {
	InspectSetup(ctx context.Context) setup.Plan
	StartServerSetup(ctx context.Context) error
	StartModelSetup(ctx context.Context, req setup.Request) error
	CancelSetup(ctx context.Context) error
}

func (l Local) InspectSetup(ctx context.Context) setup.Plan {
	var cfg *config.Config
	if l.Paths.Config != "" {
		if loaded, err := config.Load(l.Paths.Config); err == nil {
			cfg = loaded
		}
	}
	if cfg == nil && l.Watch != nil {
		cfg = l.Watch.Config
	}
	return setup.Inspect(cfg, l.Paths.State)
}

func (l Local) StartServerSetup(ctx context.Context) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	return worker.Post(ctx, l.Paths, "/setup", setup.Request{Server: true}, nil)
}

func (l Local) StartModelSetup(ctx context.Context, req setup.Request) error {
	if err := worker.EnsureControl(ctx, l.Paths); err != nil {
		return err
	}
	return worker.Post(ctx, l.Paths, "/setup", req, nil)
}

func (l Local) CancelSetup(ctx context.Context) error {
	return worker.Post(ctx, l.Paths, "/setup/cancel", struct{}{}, nil)
}

func (s *State) startWorkerSetup(ctx context.Context, source Source) bool {
	sc, ok := source.(SetupController)
	if !ok {
		s.Notice = "Setup is not supported here."
		return false
	}
	if s.Details.Setup != nil && s.Details.Setup.Active {
		s.Notice = "Setup is already running. Press c to cancel."
		return false
	}
	plan := sc.InspectSetup(ctx)
	if plan.NeedsLlama {
		if err := sc.StartServerSetup(ctx); err != nil {
			s.Notice = "Setup failed: " + err.Error()
			return false
		}
		s.Notice = "Installing llama.cpp in the background. Press c to cancel."
		return true
	}
	if plan.LlamaManual != "" {
		s.Notice = text.Line(plan.LlamaManual)
		return false
	}
	if len(plan.Packages) > 0 {
		pkg := plan.Packages[0]
		if len(pkg.Command) > 0 {
			s.Notice = "Run in terminal: " + strings.Join(pkg.Command, " ")
		} else {
			s.Notice = "Install package " + pkg.Package + " with your package manager."
		}
		return false
	}
	s.Notice = "Everything is ready."
	return false
}

func (s *State) cancelWorkerSetup(ctx context.Context, source Source) bool {
	sc, ok := source.(SetupController)
	if !ok {
		s.Notice = "Cancel setup is not supported here."
		return false
	}
	if err := sc.CancelSetup(ctx); err != nil {
		s.Notice = "Cancel setup failed: " + err.Error()
		return false
	}
	s.Notice = "Cancelling setup..."
	return true
}

// HandleModelInputChar processes one typed or pasted character while ViewModelInput is active.
func (s *State) HandleModelInputChar(ctx context.Context, r rune, source Source) (quit, refresh bool) {
	switch r {
	case 3:
		return true, false
	case 0x1b:
		s.View = ViewModels
		s.ModelInput = ""
		s.Notice = "Model download cancelled."
		return false, false
	case '\r', '\n':
		return false, s.submitModelInput(ctx, source)
	case 0x7f, 0x08:
		if len(s.ModelInput) > 0 {
			s.ModelInput = s.ModelInput[:len(s.ModelInput)-1]
		}
		return false, false
	default:
		if r >= 0x20 && r <= 0x7e && len(s.ModelInput) < maxModelInputBytes {
			s.ModelInput += string(r)
		}
		return false, false
	}
}

func (s *State) submitModelInput(ctx context.Context, source Source) bool {
	raw := strings.TrimSpace(s.ModelInput)
	s.ModelInput = ""
	if raw == "" {
		s.Notice = "Type a Hugging Face ID (ORG/NAME) or GitHub repo first."
		return false
	}
	if _, err := setup.ParseSource(raw); err != nil {
		s.Notice = err.Error()
		return false
	}
	sc, ok := source.(SetupController)
	if !ok {
		s.View = ViewMain
		s.Notice = "Model downloads are not supported here."
		return false
	}
	if err := sc.StartModelSetup(ctx, setup.Request{ID: raw}); err != nil {
		s.Notice = "Model setup failed: " + err.Error()
		return false
	}
	s.View = ViewMain
	s.Notice = "Downloading " + text.Line(raw) + " in the background. Press c to cancel."
	return true
}

func renderModelInput(state State, p palette, width, height int) []string {
	lines := []string{
		p.bold(text.Fit("Install Model", width)),
		"",
		text.Fit("Model: type a Hugging Face ID (ORG/NAME[:QUANT]) or GitHub release.", width),
		p.dim(text.Fit("The best quantization that fits this computer is chosen automatically.", width)),
		"",
	}
	shown := state.ModelInput
	if shown == "" {
		shown = "(type ORG/NAME, github:OWNER/REPO, or URL)"
	}
	lines = append(lines, kvLine("Model ID", text.Line(shown), width, p, state.ModelInput != ""))
	lines = append(lines, "", p.dim(text.Fit("Enter download  Backspace delete  Esc back", width)))
	return clampLines(lines, height)
}

func (s *State) handleModels(ctx context.Context, key Key, source Source) (bool, bool) {
	if key == KeyEsc {
		s.View = ViewMain
		s.Notice = ""
		return false, false
	}
	if key == KeyAlways {
		s.View, s.ModelInput, s.Notice = ViewModelInput, "", ""
		return false, false
	}
	models := s.Details.Models
	if len(models) == 0 {
		return false, false
	}
	switch key {
	case KeyUp:
		s.SelectedModel = clamp(s.SelectedModel-1, 0, len(models)-1)
	case KeyDown:
		s.SelectedModel = clamp(s.SelectedModel+1, 0, len(models)-1)
	case KeyEnter:
		ctrl, ok := source.(Controller)
		if !ok {
			s.Notice = "Model selection is not supported here."
			return false, false
		}
		choice := models[clamp(s.SelectedModel, 0, len(models)-1)]
		target := choice.Name
		if choice.Path != "" {
			target = choice.Path
		}
		if s.workerWorking() && !choice.Selected {
			s.ConfirmAction, s.ConfirmTarget, s.Notice = "model", target, ""
			return false, false
		}
		if err := ctrl.SelectModel(ctx, target); err != nil {
			s.Notice = "Select model failed: " + err.Error()
			return false, false
		}
		s.View = ViewMain
		s.Notice = "Selected model " + choice.Name + "."
		return false, true
	}
	return false, false
}
