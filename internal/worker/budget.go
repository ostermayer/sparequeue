package worker

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

// ModelBudget returns the memory budget for choosing a model quantization:
// separate GPU VRAM when readable (AMD sysfs or nvidia-smi), and system RAM.
func ModelBudget() setup.Budget {
	free, err := freeMemoryGiB()
	var ram int64
	if err == nil && free > 0 {
		ram = int64(free) * bytesPerGiB
	}
	return setup.Budget{
		VRAM: budgetFromBytes(gpuMemoryBytes()),
		RAM:  budgetFromBytes(ram),
	}
}

// budgetFromBytes reserves 20% (at least 1 GiB when >2 GiB) for context and KV cache.
func budgetFromBytes(total int64) int64 {
	if total <= 0 {
		return 0
	}
	budget := total * 4 / 5
	if total > 2*bytesPerGiB && total-budget < bytesPerGiB {
		budget = total - bytesPerGiB
	}
	return budget
}

// readAMDVram returns the memory of the largest separate AMD card. A chip that
// shares main memory reports only a small reserved part, so it does not count.
func readAMDVram(drmRoot string) int64 {
	matches, err := filepath.Glob(filepath.Join(drmRoot, "card*", "device", "mem_info_vram_total"))
	if err != nil {
		return 0
	}
	var best int64
	for _, p := range matches {
		if sharedMemory(filepath.Dir(p)) {
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		if err == nil && n > best {
			best = n
		}
	}
	return best
}

// The third byte of gpu_metrics is the format: 1 for separate cards, 2 and 3
// for chips that share main memory.
func sharedMemory(device string) bool {
	b, err := os.ReadFile(filepath.Join(device, "gpu_metrics"))
	return err == nil && len(b) > 2 && b[2] >= 2
}

func parseNvidiaSmi(out string) int64 {
	var best int64
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		mib, err := strconv.ParseInt(line, 10, 64)
		if err == nil && mib > 0 {
			bytes := mib << 20
			if bytes > best {
				best = bytes
			}
		}
	}
	return best
}

func pickCatalogModel(cat setup.Catalog, name string) (setup.Model, bool) {
	if name != "" {
		for _, m := range cat.Models {
			if m.Name == name {
				return m, true
			}
		}
		return setup.Model{}, false
	}
	if cat.Default >= 0 && cat.Default < len(cat.Models) {
		return cat.Models[cat.Default], true
	}
	return setup.Model{}, false
}

// resolveLlamaDir is the single server resolver used by setup, status, and worker startup.
// found is true when the server was auto-discovered (not managed and not user-set).
func resolveLlamaDir(w config.Worker, stateDir string) (dir string, found bool) {
	if setup.Server(w.LlamaFolder) {
		return w.LlamaFolder, w.LlamaFolderFound
	}
	if stateDir != "" && (setup.Managed(stateDir, w.LlamaFolder) || w.LlamaFolderFound) {
		if existing, ok := setup.FindExistingServer(); ok {
			return existing, true
		}
	}
	return w.LlamaFolder, w.LlamaFolderFound
}

func canRunSandboxTest(w config.Worker, stateDir string) bool {
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("bwrap"); err != nil {
			return false
		}
	}
	dir, _ := resolveLlamaDir(w, stateDir)
	return setup.Server(dir) && w.Model != "" && !missesLibraries(stateDir, dir)
}

// missesLibraries reports whether our own build still needs a system package.
// A test would only repeat that, and setup would never reach the package question.
func missesLibraries(stateDir, dir string) bool {
	return setup.Managed(stateDir, dir) && len(setup.MissingRuntimePackages(setup.Distribution(), dir)) > 0
}
