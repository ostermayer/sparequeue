package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func looksLikeLocalPath(arg string) (string, bool) {
	if strings.HasPrefix(arg, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, arg[2:]), true
		}
	}
	if filepath.IsAbs(arg) || strings.HasPrefix(arg, "./") || strings.HasPrefix(arg, "../") {
		return arg, true
	}
	if strings.HasSuffix(strings.ToLower(arg), ".gguf") {
		if _, err := os.Lstat(arg); err == nil {
			return arg, true
		}
	}
	if info, err := os.Lstat(arg); err == nil && info.IsDir() {
		return arg, true
	}
	return "", false
}

func (c command) useLocalPath(ctx context.Context, p config.Paths, rawPath string, out io.Writer) error {
	// The worker runs in another folder, so a relative path would mean another file there.
	rawPath, err := filepath.Abs(rawPath)
	if err != nil {
		return err
	}
	if err := worker.EnsureControl(ctx, p); err != nil {
		return err
	}
	var added struct {
		Dir  bool   `json:"dir"`
		Path string `json:"path"`
	}
	if err := worker.Post(ctx, p, "/models/add", map[string]string{"path": rawPath}, &added); err != nil {
		return err
	}
	if added.Dir {
		fmt.Fprintf(out, "Added model folder %s. Run sq models to see models found there.\n", text.Line(added.Path))
		return nil
	}
	return activateExistingModelCLI(ctx, p, added.Path, out, false)
}

func activateExistingModelCLI(ctx context.Context, p config.Paths, modelPath string, out io.Writer, inJoin bool) error {
	if err := worker.EnsureControl(ctx, p); err != nil {
		return err
	}
	if err := worker.Post(ctx, p, "/setup", setup.Request{Path: modelPath}, nil); err != nil {
		return err
	}
	prog, err := waitSetup(ctx, p, out)
	if err != nil {
		return err
	}
	if prog != nil && prog.Error != "" {
		if prog.ToolFail {
			return fmt.Errorf("%w; choose another model", errToolCallFailed)
		}
		if prog.LlamaFail {
			ok, ferr := offerManagedLlama(ctx, p, prog.Error, out)
			if ferr != nil {
				return ferr
			}
			if ok {
				return activateExistingModelCLI(ctx, p, modelPath, out, inJoin)
			}
		}
		return errors.New(prog.Error)
	}
	name := worker.ModelName(modelPath)
	if prog != nil && prog.Untested {
		fmt.Fprintf(out, "Model selected (not tested): %s. Run sq setup, then sq worker test.\n", text.Line(name))
		return nil
	}
	if inJoin {
		fmt.Fprintf(out, "Model ready: %s.\n", text.Line(name))
	} else {
		fmt.Fprintf(out, "Model ready: %s. Next: sq start\n", text.Line(name))
	}
	return nil
}

// offerManagedLlama offers SpareQueue's pinned llama.cpp build after a found server failed.
func offerManagedLlama(ctx context.Context, p config.Paths, reason string, out io.Writer) (bool, error) {
	fmt.Fprintf(out, "The existing llama-server did not pass the sandbox test: %s\n", text.Line(reason))
	build, berr := setup.SystemBuild()
	if berr != nil || !interactive(out) {
		return false, nil
	}
	mb := max(int((build.Size+(1<<20)-1)/(1<<20)), 1)
	ok, cerr := dialog(os.Stdin, out).confirm(ctx, fmt.Sprintf("Install SpareQueue's llama.cpp (%d MB) now?", mb), true)
	if cerr != nil || !ok {
		return false, cerr
	}
	if err := worker.Post(ctx, p, "/setup", setup.Request{Server: true}, nil); err != nil {
		return false, err
	}
	sprog, err := waitSetup(ctx, p, out)
	if err != nil {
		return false, err
	}
	if sprog != nil && sprog.Error != "" {
		return false, errors.New(sprog.Error)
	}
	fmt.Fprintf(out, "Installed llama.cpp %s.\n", setup.Version)
	return true, nil
}

func formatModelOrigin(m worker.Model) string {
	if m.Place != "" {
		return m.Place
	}
	if m.Source != "" {
		return m.Source
	}
	return "SpareQueue"
}

// betterDefault prefers a fast model, then the larger one.
func betterDefault(a, b worker.Model) bool {
	if a.Slow != b.Slow {
		return b.Slow
	}
	return a.SizeBytes > b.SizeBytes
}

func chooseLocal(ctx context.Context, p config.Paths, models []worker.Model, out io.Writer, inJoin bool) error {
	best, fits := -1, 0
	for i, m := range models {
		if m.Fits {
			if best < 0 || betterDefault(m, models[best]) {
				best = i
			}
			fits++
		}
	}
	if fits == 1 && len(models) > 0 && !models[best].External {
		return selectLocalModel(ctx, p, models[best].Path)
	}
	if !interactive(out) {
		return errors.New("choose a model with sq model NAME or install one with sq model ORG/NAME")
	}
	for i, m := range models {
		extra := ""
		if m.External {
			extra = "  found on this computer (" + text.Line(formatModelOrigin(m)) + ")"
		} else if m.Place != "" {
			extra = "  (" + text.Line(m.Place) + ")"
		}
		fmt.Fprintf(out, "%d  %s  %s  %s%s\n", i+1, text.Line(m.Name), config.FormatBytes(m.SizeBytes), fitLabel(m.Fits, m.Slow), extra)
	}
	pick := func(m worker.Model) error {
		if m.External {
			return activateExistingModelCLI(ctx, p, m.Path, out, inJoin)
		}
		target := m.Path
		if target == "" {
			target = m.Name
		}
		return selectLocalModel(ctx, p, target)
	}
	q := dialog(os.Stdin, out)
	for {
		dropped, err := q.ignored(ctx)
		if err != nil {
			return err
		}
		if dropped {
			best = -1
		}
		prompt := "Model: choose a number or type a Hugging Face ID"
		if len(models) == 0 {
			prompt = "Model: type a Hugging Face ID (for example ORG/NAME)"
		} else if best >= 0 {
			prompt += fmt.Sprintf(" [%d]", best+1)
		}
		ans, err := q.read(ctx, prompt)
		if err != nil {
			return err
		}
		if q.extra {
			q.extra = false
			best = -1
			fmt.Fprintln(out, "Extra text was ignored.")
			continue
		}
		if ans == "" && best >= 0 {
			err := pick(models[best])
			if errors.Is(err, errToolCallFailed) {
				fmt.Fprintln(out, err.Error())
				continue
			}
			return err
		}
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(models) {
			err := pick(models[n-1])
			if errors.Is(err, errToolCallFailed) {
				fmt.Fprintln(out, err.Error())
				continue
			}
			return err
		}
		if i := slices.IndexFunc(models, func(m worker.Model) bool { return ans == m.Name }); i >= 0 {
			err := pick(models[i])
			if errors.Is(err, errToolCallFailed) {
				fmt.Fprintln(out, err.Error())
				continue
			}
			return err
		}
		if _, err := setup.ParseSource(ans); err == nil {
			err := (command{action: "model", model: ans}).installModelFromSource(ctx, p, ans, out, inJoin)
			if errors.Is(err, errToolCallFailed) {
				fmt.Fprintln(out, err.Error())
				continue
			}
			return err
		}
		fmt.Fprintln(out, "Choose a number or type a Hugging Face ID (for example ORG/NAME).")
	}
}

func selectLocalModel(ctx context.Context, p config.Paths, name string) error {
	if err := worker.EnsureControl(ctx, p); err != nil {
		return err
	}
	return worker.Post(ctx, p, "/model", map[string]string{"name": name}, nil)
}
