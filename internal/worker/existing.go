package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/setup"
)

const sourcesFileName = "model-sources.json"

// SavedSources persists user-added model folders and files in STATE/model-sources.json.
type SavedSources struct {
	Folders []string `json:"folders,omitempty"`
	Files   []string `json:"files,omitempty"`
}

func LoadSources(stateDir string) (SavedSources, error) {
	if stateDir == "" {
		return SavedSources{}, nil
	}
	var s SavedSources
	data, err := os.ReadFile(filepath.Join(stateDir, sourcesFileName))
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return SavedSources{}, err
	}
	return s, nil
}

// AddModelSource validates and persists a local .gguf file or folder path in STATE/model-sources.json.
func AddModelSource(stateDir, rawPath string) (isDir bool, resolved string, err error) {
	abs, err := filepath.Abs(rawPath)
	if err != nil {
		return false, "", err
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return false, "", err
	}
	if info.IsDir() {
		realDir, err := filepath.EvalSymlinks(abs)
		if err != nil {
			return false, "", err
		}
		if err := saveAddedSource(stateDir, realDir, true); err != nil {
			return false, "", err
		}
		return true, realDir, nil
	}
	if !strings.HasSuffix(strings.ToLower(abs), ".gguf") {
		return false, "", errors.New("choose a .gguf model file or a folder containing .gguf files")
	}
	if !llm.ValidModel(ModelName(abs)) {
		return false, "", errors.New("invalid model file name")
	}
	mounts, err := (sandbox.Spec{Model: abs}).ModelMounts()
	if err != nil {
		return false, "", err
	}
	for _, m := range mounts {
		if !hasGGUFMagic(m.Source) {
			return false, "", fmt.Errorf("%s is not a valid GGUF file", filepath.Base(m.Target))
		}
	}
	if err := saveAddedSource(stateDir, mounts[0].Target, false); err != nil {
		return false, "", err
	}
	return false, mounts[0].Target, nil
}

func saveAddedSource(stateDir, path string, isDir bool) error {
	if stateDir == "" {
		return nil
	}
	if err := files.PrivateFolder(stateDir); err != nil {
		return err
	}
	lock, err := files.Lock(filepath.Join(stateDir, sourcesFileName+".lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	s, err := LoadSources(stateDir)
	if err != nil {
		s = SavedSources{}
	}
	if isDir {
		if !slices.Contains(s.Folders, path) {
			s.Folders = append(s.Folders, path)
		}
	} else {
		if !slices.Contains(s.Files, path) {
			s.Files = append(s.Files, path)
		}
	}
	return files.WriteJSON(filepath.Join(stateDir, sourcesFileName), s)
}

func hasGGUFMagic(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [4]byte
	_, err = io.ReadFull(f, hdr[:])
	return err == nil && string(hdr[:]) == "GGUF"
}

func skipAuxiliaryGGUF(base string) bool {
	lower := strings.ToLower(base)
	return strings.Contains(lower, "mmproj") ||
		strings.Contains(lower, "embed") ||
		strings.HasPrefix(lower, "mtp-") ||
		strings.Contains(lower, "-mtp-") ||
		strings.Contains(lower, "_mtp_")
}

func shortPlace(dir string) string {
	home, _ := os.UserHomeDir()
	clean := filepath.Clean(dir)
	if home != "" && strings.HasPrefix(clean, home+string(os.PathSeparator)) {
		return "~/" + strings.TrimPrefix(clean, home+string(os.PathSeparator))
	}
	return clean
}

func modelPlace(m Model) string {
	if m.Source != "" && m.Path != "" {
		return m.Source + " (" + shortPlace(filepath.Dir(m.Path)) + ")"
	}
	return shortPlace(filepath.Dir(m.Path))
}

func (c *control) activateExistingModel(ctx context.Context, modelPath string, paths config.Paths, home string) (toolFail, llamaFail bool, err error) {
	return c.activateModel(ctx, activateModelOpts{
		modelPath: modelPath, paths: paths, home: home,
		runTest: func(ctx context.Context, w Worker, onPhase func(string)) error {
			return w.testUnlocked(ctx, onPhase)
		},
	})
}

func (c *control) removeModel(name string) error {
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	c.lockChange()
	defer c.mu.Unlock()
	return c.removeModelCtx(ctx, name)
}

func (c *control) removeModelCtx(ctx context.Context, name string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.setupModel != "" && ModelName(c.setupModel) == name {
		return errors.New("wait for the model test to finish before removing it")
	}
	cfg, state := c.worker.Config, c.worker.Paths.State
	folder := modelFolder(cfg)
	var parts []string
	var infos []os.FileInfo
	var err error
	c.outside(func() {
		parts, infos, err = setup.VerifyRemove(ctx, folder, name)
		if err != nil && ctx.Err() == nil {
			for _, m := range discoverModels(cfg, state, 0, 0) {
				if m.Name == name && m.External {
					err = errors.New("SpareQueue does not remove models it did not download; delete the file yourself at " + m.Path)
					break
				}
			}
		}
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.ctx != nil && c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	if c.setupModel != "" && len(parts) > 0 && sameModelPath(c.setupModel, parts[0]) {
		return errors.New("wait for the model test to finish before removing it")
	}
	selectedRemoved := len(parts) > 0 && sameModelPath(c.worker.Config.Model, parts[0])
	if err := setup.DeleteVerified(folder, parts, infos); err != nil {
		return err
	}
	if selectedRemoved {
		c.inactive()
		next := c.worker.Config
		next.Model = ""
		if err := c.save(next); err != nil {
			return err
		}
	}
	return nil
}
