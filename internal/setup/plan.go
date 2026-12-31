package setup

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/text"
)

const tokenFile = "hf-token"

// Progress describes an active or recently finished local setup download or test.
type Progress struct {
	Active          bool      `json:"active"`
	Phase           string    `json:"phase,omitempty"` // llama, model, testing, done, cancelled, error
	Detail          string    `json:"detail,omitempty"`
	Error           string    `json:"error,omitempty"`
	Done            int64     `json:"done,omitempty"`
	Total           int64     `json:"total,omitempty"`
	Speed           int64     `json:"speed,omitempty"` // bytes/sec
	Started         time.Time `json:"started,omitempty"`
	ToolFail        bool      `json:"tool_fail,omitempty"`
	LlamaFail       bool      `json:"llama_fail,omitempty"`
	Gated           bool      `json:"gated,omitempty"`
	Untested        bool      `json:"untested,omitempty"`
	SkippedActivate bool      `json:"skipped_activate,omitempty"`
}

// Request starts a background setup operation on the private local worker socket.
type Request struct {
	Server     bool   `json:"server,omitempty"`
	ID         string `json:"id,omitempty"`
	Path       string `json:"path,omitempty"` // local existing GGUF file path to test and activate
	Revision   string `json:"revision,omitempty"`
	Name       string `json:"name,omitempty"`
	Token      string `json:"token,omitempty"`
	Unverified bool   `json:"unverified,omitempty"`
}

// SystemPackage describes a package manager step (bubblewrap, git, or optional clipboard tool).
type SystemPackage struct {
	Label    string
	Package  string
	Command  []string
	UsesSudo bool
	Optional bool
}

// Plan reports what is missing on this computer for its configured role(s).
type Plan struct {
	Dist          string
	NeedsLlama    bool
	ExistingLlama string // existing llama-server directory found on PATH/Homebrew/system
	LlamaBuild    Build
	LlamaManual   string // non-empty when official binary cannot run here
	Packages      []SystemPackage
	Optional      []SystemPackage
}

// Ready reports whether all required dependencies are present.
func (p Plan) Ready() bool {
	return !p.NeedsLlama && p.LlamaManual == "" && len(p.Packages) == 0
}

// Summary returns a short plain-English prompt of what is missing.
func (p Plan) Summary() string {
	var parts []string
	if p.NeedsLlama {
		mb := max(int((p.LlamaBuild.Size+(1<<20)-1)/(1<<20)), 1)
		parts = append(parts, fmt.Sprintf("llama.cpp (%d MB)", mb))
	}
	for _, pkg := range p.Packages {
		parts = append(parts, pkg.Label)
	}
	if len(parts) == 0 {
		return ""
	}
	if len(parts) == 1 {
		return "This computer needs " + parts[0] + "."
	}
	return "This computer needs " + strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1] + "."
}

// Inspect checks missing dependencies for cfg on this computer.
func Inspect(cfg *config.Config, state string) Plan {
	dist := Distribution()
	plan := Plan{Dist: dist}
	isHub := cfg != nil && cfg.Hub != nil
	isWorker := cfg == nil || cfg.Worker != nil

	if isHub {
		if _, err := exec.LookPath("git"); err != nil {
			plan.Packages = append(plan.Packages, makePkg(dist, "git", "git", false))
		}
	}
	if isWorker {
		if runtime.GOOS == "linux" {
			if _, err := exec.LookPath("bwrap"); err != nil {
				plan.Packages = append(plan.Packages, makePkg(dist, "Bubblewrap", "bubblewrap", false))
			}
			if os.Getenv("WAYLAND_DISPLAY") != "" {
				if _, err := exec.LookPath("wl-copy"); err != nil {
					plan.Optional = append(plan.Optional, makePkg(dist, "wl-clipboard", "wl-clipboard", true))
				}
			} else if os.Getenv("DISPLAY") != "" {
				if _, err := exec.LookPath("xclip"); err != nil {
					plan.Optional = append(plan.Optional, makePkg(dist, "xclip", "xclip", true))
				}
			}
		}
		llamaFolder := filepath.Join(state, "llama")
		llamaFound := false
		if cfg != nil && cfg.Worker != nil {
			if cfg.Worker.LlamaFolder != "" {
				llamaFolder = cfg.Worker.LlamaFolder
			}
			llamaFound = cfg.Worker.LlamaFolderFound
		}
		// An own user-set llama_folder always wins and is never changed.
		if Managed(state, llamaFolder) || llamaFound {
			if llamaFolder != Installed(state) || !Server(llamaFolder) {
				if existingDir, ok := FindExistingServer(); ok {
					plan.ExistingLlama = existingDir
					build, err := SystemBuild()
					failed := ServerFailed(state, existingDir)
					if err == nil {
						plan.LlamaBuild, plan.NeedsLlama = build, failed
					} else if failed {
						plan.LlamaManual = err.Error()
					}
				} else if build, err := SystemBuild(); err != nil {
					plan.LlamaManual = err.Error()
				} else {
					plan.NeedsLlama = true
					plan.LlamaBuild = build
				}
				if plan.NeedsLlama {
					plan.Packages = append(plan.Packages, MissingRuntimePackages(dist, "")...)
				}
			} else if Managed(state, llamaFolder) {
				plan.Packages = append(plan.Packages, MissingRuntimePackages(dist, llamaFolder)...)
			}
		} else if !Server(llamaFolder) {
			plan.LlamaManual = "Install llama-server in " + llamaFolder + " or remove worker.llama_folder to let SpareQueue install it."
		}
	}
	return plan
}

func makePkg(dist, label, pkg string, optional bool) SystemPackage {
	cmd := Package(dist, pkg)
	usesSudo := len(cmd) > 0 && cmd[0] == "sudo"
	return SystemPackage{Label: label, Package: pkg, Command: cmd, UsesSudo: usesSudo, Optional: optional}
}

// ResolveToken reads the Hugging Face token from HF_TOKEN or a private 0600 file in state.
func ResolveToken(state string) string {
	if tok := strings.TrimSpace(os.Getenv("HF_TOKEN")); tok != "" {
		return tok
	}
	if state == "" {
		return ""
	}
	f, err := files.OpenOwned(filepath.Join(state, tokenFile))
	if err != nil {
		return ""
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// SaveToken stores a Hugging Face token in STATE/hf-token with mode 0600.
func SaveToken(state, token string) error {
	if state == "" || strings.TrimSpace(token) == "" {
		return nil
	}
	if err := files.PrivateFolder(state); err != nil {
		return err
	}
	return files.Write(filepath.Join(state, tokenFile), []byte(strings.TrimSpace(token)+"\n"))
}

// FormatProgress formats download progress with size, speed, and estimated time left.
func FormatProgress(p Progress) string {
	return FormatProgressWidth(p, 0)
}

// FormatProgressWidth formats progress to fit width display columns when width > 0,
// shortening the file name first so percentage, speed, and time left stay visible.
func FormatProgressWidth(p Progress, width int) string {
	if p.Phase == "testing" {
		if p.Detail == "" {
			return "Testing in sandbox..."
		}
		d := text.Line(p.Detail)
		if !strings.HasSuffix(d, "...") {
			d += "..."
		}
		if width > 0 {
			return text.Fit(d, width)
		}
		return d
	}
	if p.Total <= 0 {
		line := "Installing..."
		if p.Detail != "" {
			line = "Installing " + text.Line(p.Detail) + "..."
		}
		if width > 0 {
			return text.Fit(line, width)
		}
		return line
	}
	pct := min(int(p.Done*100/p.Total), 100)
	stats := fmt.Sprintf("%s / %s (%d%%)", config.FormatBytes(p.Done), config.FormatBytes(p.Total), pct)
	if p.Speed > 0 {
		stats += fmt.Sprintf("  %s/s", config.FormatBytes(p.Speed))
		if rem := p.Total - p.Done; rem > 0 {
			secs := max(rem/p.Speed, 1)
			stats += fmt.Sprintf("  %s left", (time.Duration(secs) * time.Second).String())
		}
	}
	detail := text.Line(p.Detail)
	if detail == "" {
		if width > 0 {
			return text.Fit(stats, width)
		}
		return stats
	}
	if width > 0 {
		avail := width - text.Width(stats) - 2
		if avail >= 6 {
			detail = text.Fit(detail, avail)
			return detail + ": " + stats
		}
		return text.Fit(stats, width)
	}
	return detail + ": " + stats
}
