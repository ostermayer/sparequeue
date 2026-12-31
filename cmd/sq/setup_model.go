package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fetch"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

var errToolCallFailed = errors.New("this model could not call tools in the sandbox test")

func (c command) runModels(ctx context.Context, p config.Paths, cfg *config.Worker, out io.Writer) error {
	if cfg == nil {
		return errors.New("this command needs a worker configuration")
	}
	if c.sub == "remove" {
		if !c.yes {
			if !interactive(out) {
				return fmt.Errorf("confirm with sq models remove %s --yes", c.name)
			}
			ok, err := dialog(os.Stdin, out).confirm(ctx, "Remove downloaded model "+c.name+"?", false)
			if err != nil || !ok {
				return err
			}
		}
		if err := worker.EnsureControl(ctx, p); err != nil {
			return err
		}
		if err := worker.Post(ctx, p, "/models/remove", map[string]string{"name": c.name}, nil); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed model %s.\n", text.Line(c.name))
		return nil
	}
	list := worker.ModelsFor(*cfg, p.State)
	if len(list) == 0 {
		fmt.Fprintln(out, "No local models yet. Install one with sq model ORG/NAME or add a path with sq model /path/file.gguf.")
		return nil
	}
	for _, m := range list {
		fit := fitLabel(m.Fits, m.Slow)
		mark := " "
		if m.Selected {
			mark = "*"
		}
		origin := formatModelOrigin(m)
		fmt.Fprintf(out, "%s %s  %s  %s  [%s]\n", mark, text.Line(m.Name), config.FormatBytes(m.SizeBytes), fit, text.Line(origin))
	}
	return nil
}

func fitLabel(fits, slow bool) string {
	if !fits {
		return "does not fit"
	}
	if slow {
		return "fits, slow"
	}
	return "fits"
}

func (c command) runModelCommand(ctx context.Context, p config.Paths, cfg *config.Worker, out io.Writer) error {
	if cfg == nil {
		return errors.New("this command needs a worker configuration")
	}
	// Local file (.gguf) or folder path.
	if localPath, ok := looksLikeLocalPath(c.model); ok {
		return c.useLocalPath(ctx, p, localPath, out)
	}
	// If c.model matches an already-present local model, select/test it directly.
	if llm.ValidModel(c.model) {
		var matches []worker.Model
		for _, m := range worker.ModelsFor(*cfg, p.State) {
			if m.Name == c.model {
				matches = append(matches, m)
			}
		}
		if len(matches) > 1 {
			fmt.Fprintf(out, "More than one model is named %s:\n", text.Line(c.model))
			for _, m := range matches {
				fmt.Fprintf(out, "  %s  (%s)\n", text.Line(m.Path), text.Line(formatModelOrigin(m)))
			}
			return errors.New("choose one by passing its path to sq model /path/file.gguf")
		}
		if len(matches) == 1 {
			if matches[0].External {
				return activateExistingModelCLI(ctx, p, matches[0].Path, out, false)
			}
			if err := selectLocalModel(ctx, p, matches[0].Path); err != nil {
				return err
			}
			return printStatus(ctx, p, *cfg, out, false)
		}
	}
	// Otherwise treat as a Hugging Face ID, GitHub repo, or URL.
	if _, err := setup.ParseSource(c.model); err != nil {
		return err
	}
	return c.installModelFromSource(ctx, p, c.model, out, false)
}

func (c command) installModelFromSource(ctx context.Context, p config.Paths, rawID string, out io.Writer, inJoin bool) error {
	token := setup.ResolveToken(p.State)
	budget := worker.ModelBudget()
	cat, err := setup.Lookup(ctx, fetch.Client{Token: token}, rawID, budget)
	if errors.Is(err, fetch.ErrGated) {
		if c.yes || !interactive(out) {
			return errors.New("this model is gated on Hugging Face; set HF_TOKEN or run interactively")
		}
		entered, herr := dialog(os.Stdin, out).hidden(ctx, "Hugging Face token")
		if herr != nil {
			return herr
		}
		token = strings.TrimSpace(entered)
		if token == "" {
			return errors.New("no Hugging Face token entered")
		}
		cat, err = setup.Lookup(ctx, fetch.Client{Token: token}, rawID, budget)
		if err != nil {
			return err
		}
		save, serr := dialog(os.Stdin, out).confirm(ctx, "Save token to private file (mode 0600)?", false)
		if serr == nil && save {
			_ = setup.SaveToken(p.State, token)
		}
	} else if err != nil {
		return err
	}

	if len(cat.Models) == 0 {
		if len(cat.Conversions) == 0 {
			return errors.New("no GGUF files found in " + cat.Source.ID)
		}
		fmt.Fprintf(out, "No GGUF files in %s. These come from other publishers:\n", text.Line(cat.Source.ID))
		for i, conv := range cat.Conversions {
			fmt.Fprintf(out, "  %d  %s\n", i+1, text.Line(conv))
		}
		if c.yes || !interactive(out) {
			return errors.New("choose a publisher explicitly with sq model PUBLISHER/REPO")
		}
		idx, err := dialog(os.Stdin, out).selectOne(ctx, "Choose a publisher (or Ctrl-C to cancel)", cat.Conversions, -1)
		if err != nil {
			return err
		}
		return c.installModelFromSource(ctx, p, cat.Conversions[idx], out, inJoin)
	}

	fmt.Fprintf(out, "Repository: %s  revision=%s  license=%s\n", text.Line(cat.Source.ID), text.Line(cat.Revision), text.Line(cat.License))
	labels := make([]string, len(cat.Models))
	for i, m := range cat.Models {
		fit := fitLabel(m.Fits, m.Slow)
		q := m.Quant
		if q == "" {
			q = "GGUF"
		}
		unv := ""
		if m.Unverified {
			unv = "  no SHA-256"
		}
		labels[i] = fmt.Sprintf("%s  %s  %s  %s%s", text.Line(m.Name), q, config.FormatBytes(m.Size), fit, unv)
	}

	choice := cat.Default
	if c.yes {
		if choice < 0 {
			return errors.New("no quantization fits this computer's free memory")
		}
	} else if !interactive(out) {
		if choice < 0 {
			return errors.New("no quantization fits; specify ORG/NAME:QUANT or run interactively")
		}
	} else {
		sel, err := dialog(os.Stdin, out).selectOne(ctx, "Model", labels, choice)
		if err != nil {
			return err
		}
		choice = sel
	}
	chosen := cat.Models[choice]

	allowUnverified := false
	if chosen.Unverified {
		if c.yes || !interactive(out) {
			return errors.New("no published SHA-256 digest for this model; run interactively to confirm")
		}
		fmt.Fprintf(out, "No published SHA-256 digest for %s.\n", text.Line(chosen.Name))
		ok, err := dialog(os.Stdin, out).confirm(ctx, "Download without a published SHA-256?", false)
		if err != nil || !ok {
			return err
		}
		allowUnverified = true
	}

	if err := worker.EnsureControl(ctx, p); err != nil {
		return err
	}
	req := setup.Request{
		ID:         rawID,
		Revision:   cat.Revision,
		Name:       chosen.Name,
		Token:      token,
		Unverified: allowUnverified,
	}
	prog, err := c.runModelSetupRequest(ctx, p, req, out)
	if err != nil {
		return err
	}
	if prog != nil && prog.Gated && !c.yes && interactive(out) {
		entered, herr := dialog(os.Stdin, out).hidden(ctx, "Hugging Face token")
		if herr != nil {
			return herr
		}
		tok := strings.TrimSpace(entered)
		if tok == "" {
			return errors.New("no Hugging Face token entered")
		}
		req.Token = tok
		prog, err = c.runModelSetupRequest(ctx, p, req, out)
		if err != nil {
			return err
		}
		if prog == nil || prog.Error == "" {
			if save, serr := dialog(os.Stdin, out).confirm(ctx, "Save token to private file (mode 0600)?", false); serr == nil && save {
				_ = setup.SaveToken(p.State, tok)
			}
		}
	}
	if prog != nil && prog.Error != "" && prog.LlamaFail {
		if ok, ferr := offerManagedLlama(ctx, p, prog.Error, out); ferr != nil {
			return ferr
		} else if ok {
			if prog, err = c.runModelSetupRequest(ctx, p, req, out); err != nil {
				return err
			}
		}
	}
	if prog != nil && prog.Error != "" {
		if prog.ToolFail {
			return fmt.Errorf("%w; choose another model (remove it with sq models remove %s if you want the space back)", errToolCallFailed, text.Line(prog.Detail))
		}
		return errors.New(prog.Error)
	}
	if prog != nil && prog.SkippedActivate {
		fmt.Fprintln(out, text.Line(prog.Detail))
		return nil
	}
	if prog != nil && prog.Untested {
		fmt.Fprintf(out, "Model downloaded (not tested): %s. Run sq setup, then sq worker test.\n", text.Line(chosen.Name))
		return nil
	}
	if inJoin {
		fmt.Fprintf(out, "Model ready: %s.\n", text.Line(chosen.Name))
	} else {
		fmt.Fprintf(out, "Model ready: %s. Next: sq start\n", text.Line(chosen.Name))
	}
	return nil
}

func (c command) runModelSetupRequest(ctx context.Context, p config.Paths, req setup.Request, out io.Writer) (*setup.Progress, error) {
	if err := worker.Post(ctx, p, "/setup", req, nil); err != nil {
		return nil, err
	}
	return waitSetup(ctx, p, out)
}
