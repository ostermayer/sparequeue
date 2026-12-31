package worker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/sandbox"
	"github.com/ostermayer/sparequeue/internal/setup"
)

type Model struct {
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
	Source    string `json:"source,omitempty"`
	Place     string `json:"place,omitempty"`
	External  bool   `json:"external,omitempty"`
	SizeBytes int64  `json:"size_bytes"`
	Fits      bool   `json:"fits"`
	Slow      bool   `json:"slow,omitempty"`
	Selected  bool   `json:"selected"`
}

// A fresh installation can join before a model or server exists.
func DefaultConfig(p config.Paths) config.Worker {
	return config.Worker{Name: pool.DefaultWorkerName(), PoolOnly: true, Slots: 1, Context: 131072,
		ModelFolder: filepath.Join(p.State, "models"), LlamaFolder: filepath.Join(p.State, "llama")}
}
func modelFolder(w config.Worker) string {
	if w.ModelFolder != "" {
		return w.ModelFolder
	}
	if w.Model == "" {
		return ""
	}
	return filepath.Dir(w.Model)
}
func ModelsFor(w config.Worker, stateDir string) []Model {
	free, _ := freeMemoryGiB()
	return discoverModels(w, stateDir, int64(free)*bytesPerGiB, gpuMemoryBytes())
}

func models(w config.Worker, available int64) []Model {
	return modelsWithVRAM(w, available, 0)
}

func modelsWithVRAM(w config.Worker, available, vram int64) []Model {
	return discoverModels(w, "", available, vram)
}

func missing(w config.Worker, stateDir string) []string {
	return setupStepsFor(w, stateDir, discoverModels(w, stateDir, 0, 0))
}

func setupStepsFor(w config.Worker, stateDir string, choices []Model) []string {
	var steps []string
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("bwrap"); err != nil {
			steps = append(steps, "Install Bubblewrap with sq setup.")
		}
	}
	llamaDir, found := resolveLlamaDir(w, stateDir)
	hasServer := setup.Server(llamaDir)
	if hasServer && found && setup.ServerFailed(stateDir, llamaDir) {
		if _, err := setup.SystemBuild(); err == nil {
			hasServer = false
		}
	}
	if !hasServer {
		steps = append(steps, "Install llama.cpp with sq setup.")
	} else if missesLibraries(stateDir, llamaDir) {
		steps = append(steps, "Install the missing system library with sq setup.")
	}
	mounts, mountsErr := (sandbox.Spec{Model: w.Model}).ModelMounts()
	modelOK := w.Model != "" && mountsErr == nil && len(mounts) > 0 && llm.ValidModel(ModelName(w.Model))
	if modelOK {
		if f, err := os.Stat(mounts[0].Source); err != nil || !f.Mode().IsRegular() {
			modelOK = false
		}
	}
	if !modelOK {
		if w.Model != "" && os.IsNotExist(mountsErr) {
			steps = append(steps, "The selected model disappeared ("+ModelName(w.Model)+"). Select a model in Model or run sq model NAME.")
		} else if len(choices) > 0 {
			steps = append(steps, "Select a model in Model or run sq model NAME.")
		} else {
			steps = append(steps, "Install a model with sq model ORG/NAME.")
		}
	}
	return steps
}

func (c *control) save(next config.Worker) error {
	path := c.worker.Paths.Config
	if path == "" {
		return errors.New("no configuration path")
	}
	if err := files.PrivateFolder(filepath.Dir(path)); err != nil {
		return err
	}
	lock, err := files.Lock(path + ".lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	cfg := &config.Config{}
	if _, err := os.Lstat(path); err == nil {
		cfg, err = config.Load(path)
		if err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	cfg.Worker = &next
	if err := files.WriteJSON(path, cfg); err != nil {
		return err
	}
	c.worker.Config = next
	return nil
}

func (c *control) selectModel(nameOrPath string) error {
	w := c.worker.Config
	stateDir := c.worker.Paths.State
	var choices []Model
	c.outside(func() { choices = discoverModels(w, stateDir, 0, 0) })
	var matched []Model
	for _, m := range choices {
		if nameOrPath == m.Path {
			matched = []Model{m}
			break
		}
		if nameOrPath == m.Name {
			matched = append(matched, m)
		}
	}
	if len(matched) > 1 {
		var places []string
		for _, m := range matched {
			places = append(places, m.Path)
		}
		return errors.New("more than one model has that name; choose one by path: " + strings.Join(places, ", "))
	}
	if len(matched) == 1 {
		if sameModelPath(w.Model, matched[0].Path) {
			return nil
		}
		w.Model = matched[0].Path
		if err := c.save(w); err != nil {
			return err
		}
		c.inactive()
		return nil
	}
	return errors.New("choose a model from sq models")
}

func sameModelPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func joined(p config.Paths) (*pool.Joined, error) {
	if p.State == "" {
		return nil, nil
	}
	store, err := pool.Open(p.State)
	if err != nil {
		return nil, err
	}
	j, err := store.LoadJoined()
	if errors.Is(err, pool.ErrNotJoined) {
		return nil, nil
	}
	return &j, err
}

func pendingJoin(p config.Paths) *pool.PendingJoin {
	if p.State == "" {
		return nil
	}
	store, err := pool.Open(p.State)
	if err != nil {
		return nil
	}
	pj, err := store.LoadPendingInfo()
	if err != nil {
		return nil
	}
	return &pj
}

func Inactive(ctx context.Context, p config.Paths, w config.Worker) Status {
	j, _ := joined(p)
	var pj *pool.PendingJoin
	if j == nil {
		pj = pendingJoin(p)
	}
	_ = w.Power.Complete()
	if j != nil {
		w.Name = j.WorkerName
	}
	choices := ModelsFor(w, p.State)
	return Status{History: workerHistory(p.State), Name: w.Name, Model: ModelName(w.Model), Phase: "inactive", State: llm.Inactive,
		Joined: j, Pending: pj, Models: choices, Missing: setupStepsFor(w, p.State, choices), Power: PowerState{Supply: supply(ctx, false), Settings: w.Power}}
}
