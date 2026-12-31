// Package config reads the configuration file. Unknown fields are errors, so a wrong name can't switch off a limit.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ostermayer/sparequeue/internal/files"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"time"
)

type Config struct {
	Hub    *Hub    `json:"hub"`
	Worker *Worker `json:"worker"`
}

// Hub is only on the computer that holds the queue.
type Hub struct {
	History History      `json:"history,omitempty"`
	Workers []Machine    `json:"workers"`
	Limits  Limits       `json:"limits"`
	Export  ExportLimits `json:"export,omitempty"`
}

// Machine is a worker that may connect, and how many reviews it gets at the same time.
type Machine struct {
	Name   string   `json:"name"`
	Slots  int      `json:"slots"`
	Models []string `json:"models,omitempty"` // optional pin: only these model names may be claimed
}

// Limits end a review that would never end by itself. 0 means the default.
type Limits struct {
	Attempts    int `json:"attempts"`
	Steps       int `json:"steps"`
	Repeats     int `json:"repeats"`
	Tokens      int `json:"tokens"`
	AnswerKiB   int `json:"answer_kib"`
	IdleMinutes int `json:"idle_minutes"`
	MinReads    int `json:"min_reads"`
}

func (l Limits) AnswerBytes() int    { return l.AnswerKiB * 1024 }
func (l Limits) Idle() time.Duration { return time.Duration(l.IdleMinutes) * time.Minute }

// Worker is only on a computer that runs a model.
type Worker struct {
	ModelFolder string `json:"model_folder,omitempty"`
	Power
	IdleMinutes      *int     `json:"idle_minutes,omitempty"`
	PoolOnly         bool     `json:"pool_only,omitempty"`
	Name             string   `json:"name"`
	Hub              string   `json:"hub"` // destination for ssh. Empty on the hub itself.
	LlamaFolder      string   `json:"llama_folder"`
	LlamaFolderFound bool     `json:"llama_folder_found,omitempty"`
	Model            string   `json:"model"`
	Context          int      `json:"context"` // for each slot
	Slots            int      `json:"slots"`
	Arguments        []string `json:"arguments"`
	ExtraReadOnly    []string `json:"extra_read_only"`
	MinFreeMemoryGiB int      `json:"min_free_memory_gib"`
	MainsPowerOnly   bool     `json:"mains_power_only"`
	SleepMinutes     int      `json:"sleep_minutes"` // 0: the model stays in memory
}

const (
	maxFileBytes   = 1 << 20
	maxSlots       = 64
	defaultContext = 131072
	maxLimit       = 1 << 30
)

// DefaultLimits are for a review of several hours.
var DefaultLimits = Limits{Attempts: 3, Steps: 400, Repeats: 20, Tokens: 1_000_000, AnswerKiB: 1024, IdleMinutes: 60, MinReads: 5}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	// Never starts with "-", so ssh can't take it for an option
	destinationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:-]{0,254}$`)
)

// ValidName reports whether a review or a worker can have this name. It is also a file name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// Load reads and checks the file. Other users must not be able to change it, because it names programs.
func Load(path string) (*Config, error) {
	file, err := files.OpenOwned(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("there is no configuration yet. Write %s, see docs/configuration.md", path)
	} else if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, err
	}
	config, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return config, nil
}

// Parse decodes the text of a configuration file strictly and fills in the defaults.
func Parse(data []byte) (*Config, error) {
	if len(data) > maxFileBytes {
		return nil, errors.New("the file is too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config Config
	if err := decoder.Decode(&config); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("there is more text after the end")
	}
	if config.Worker != nil {
		var raw struct {
			Worker map[string]json.RawMessage `json:"worker"`
		}
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, err
		}
		for _, name := range []string{"min_battery", "ask_seconds"} {
			if v, exists := raw.Worker[name]; exists && (string(v) == "0" || string(v) == "null") {
				return nil, fmt.Errorf("invalid %s", name)
			}
		}
	}
	return &config, config.complete()
}

func (c *Config) complete() error {
	if c.Hub == nil && c.Worker == nil {
		return errors.New(`it needs a "hub" or a "worker"`)
	}
	if c.Hub != nil {
		if err := c.Hub.complete(); err != nil {
			return fmt.Errorf("hub: %w", err)
		}
	}
	if c.Worker == nil {
		return nil
	}
	if err := c.Worker.complete(); err != nil {
		return fmt.Errorf("worker: %w", err)
	}
	if !c.Worker.PoolOnly && c.Worker.Hub == "" && (c.Hub == nil || !c.Hub.Has(c.Worker.Name)) {
		return fmt.Errorf(`worker: without "hub", %q must be in the "workers" of the hub in this file`, c.Worker.Name)
	}
	return nil
}

// Has reports whether this worker may connect.
func (h *Hub) Has(name string) bool {
	return slices.ContainsFunc(h.Workers, func(m Machine) bool { return m.Name == name })
}

func (h *Hub) complete() error {
	seen := map[string]bool{}
	for i := range h.Workers {
		machine := &h.Workers[i]
		if !ValidName(machine.Name) || seen[machine.Name] {
			return fmt.Errorf("the worker name %q is not valid or is there twice", machine.Name)
		}
		seen[machine.Name] = true
		if err := setDefault("slots", &machine.Slots, 1, maxSlots); err != nil {
			return err
		}
	}
	l, d := &h.Limits, DefaultLimits
	return errors.Join(
		h.Export.check(),
		h.History.Check(),
		setDefault("attempts", &l.Attempts, d.Attempts, maxLimit),
		setDefault("steps", &l.Steps, d.Steps, maxLimit),
		setDefault("repeats", &l.Repeats, d.Repeats, maxLimit),
		setDefault("tokens", &l.Tokens, d.Tokens, maxLimit),
		setDefault("answer_kib", &l.AnswerKiB, d.AnswerKiB, 64*1024),
		setDefault("idle_minutes", &l.IdleMinutes, d.IdleMinutes, 7*24*60),
		setDefault("min_reads", &l.MinReads, d.MinReads, maxLimit),
	)
}

func (w *Worker) complete() error {
	if err := w.Power.Complete(); err != nil {
		return err
	}
	if w.IdleMinutes != nil && (*w.IdleMinutes < 0 || *w.IdleMinutes > 7*24*60) {
		return errors.New("idle_minutes must be between 0 and 10080")
	}
	if !ValidName(w.Name) {
		return fmt.Errorf("the name %q is not valid: use a-z, 0-9 and -", w.Name)
	}
	if w.Hub != "" && !destinationPattern.MatchString(w.Hub) {
		return fmt.Errorf("hub %q is not a destination for ssh", w.Hub)
	}
	if w.ModelFolder != "" && !filepath.IsAbs(w.ModelFolder) {
		return errors.New("model_folder must be a full path")
	}
	paths := append([]string{w.LlamaFolder}, w.ExtraReadOnly...)
	if w.Model != "" || w.ModelFolder == "" {
		paths = append(paths, w.Model)
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return fmt.Errorf("%q must be a full path", path)
		}
	}
	return errors.Join(
		setDefault("context", &w.Context, defaultContext, maxLimit),
		setDefault("slots", &w.Slots, 1, maxSlots),
		setDefault("min_free_memory_gib", &w.MinFreeMemoryGiB, 0, maxLimit),
		setDefault("sleep_minutes", &w.SleepMinutes, 0, 7*24*60),
	)
}

func setDefault(name string, value *int, fallback, most int) error {
	if *value < 0 || *value > most {
		return fmt.Errorf("%s must be between 0 and %d", name, most)
	}
	if *value == 0 {
		*value = fallback
	}
	return nil
}

// Paths are the folders of SpareQueue on this computer.
type Paths struct {
	Config string // the file
	State  string // stays: reviews and the proof of the sandbox test
	Run    string // sockets and locks
}

// DefaultPaths follows the XDG rules on Linux and uses the Library folder on macOS.
func DefaultPaths() (Paths, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return Paths{}, err
	}
	config := filepath.Join(base, "sparequeue", "config.json")
	if runtime.GOOS == "darwin" {
		return Paths{Config: config, State: filepath.Join(base, "sparequeue"), Run: filepath.Join(base, "sparequeue", "run")}, nil
	}
	state := os.Getenv("XDG_STATE_HOME")
	if !filepath.IsAbs(state) {
		home, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, err
		}
		state = filepath.Join(home, ".local", "state")
	}
	state = filepath.Join(state, "sparequeue")
	return Paths{Config: config, State: state, Run: runtimeFolder(state)}, nil
}

// An ssh login can miss XDG_RUNTIME_DIR, but must find the same folder as the hub.
func runtimeFolder(state string) string {
	if folder := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(folder) {
		return filepath.Join(folder, "sparequeue")
	}
	folder := fmt.Sprintf("/run/user/%d", os.Getuid())
	if info, err := os.Stat(folder); err == nil && info.IsDir() {
		return filepath.Join(folder, "sparequeue")
	}
	return filepath.Join(state, "run")
}
