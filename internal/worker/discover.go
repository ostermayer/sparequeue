package worker

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/sandbox"
)

const (
	discoverMaxDepth   = 6
	discoverMaxEntries = 4096
	discoverDeadline   = 2 * time.Second
)

// isRootUser is a variable so tests can verify the root guard.
var isRootUser = func() bool { return os.Geteuid() == 0 }

type scanRoot struct {
	dir          string
	source       string
	external     bool
	hfCache      bool
	requireMagic bool
	flat         bool // model_folder stays flat for backwards compatibility
}

func knownScanRoots(w config.Worker, stateDir string) []scanRoot {
	var roots []scanRoot
	seen := map[string]bool{}
	add := func(r scanRoot) {
		if r.dir == "" {
			return
		}
		clean := filepath.Clean(r.dir)
		if !filepath.IsAbs(clean) || seen[clean] {
			return
		}
		info, err := os.Stat(clean)
		if err != nil || !info.IsDir() {
			return
		}
		if realDir, err := filepath.EvalSymlinks(clean); err == nil {
			if seen[realDir] {
				return
			}
			seen[realDir] = true
			r.dir = realDir
		} else {
			r.dir = clean
		}
		seen[clean] = true
		roots = append(roots, r)
	}

	// 1. Saved user folders
	if saved, err := LoadSources(stateDir); err == nil {
		for _, dir := range saved.Folders {
			add(scanRoot{dir: dir, source: shortPlace(dir), external: true, requireMagic: true})
		}
	}
	// 2. Known user caches: never search whole $HOME, never scan caches as root.
	if !isRootUser() {
		home, _ := os.UserHomeDir()
		if home != "" {
			// LM Studio
			add(scanRoot{dir: filepath.Join(home, ".lmstudio", "models"), source: "LM Studio", external: true, requireMagic: true})
			add(scanRoot{dir: filepath.Join(home, ".cache", "lm-studio", "models"), source: "LM Studio", external: true, requireMagic: true})
			if runtime.GOOS == "darwin" {
				add(scanRoot{dir: filepath.Join(home, "Library", "Application Support", "LM Studio", "models"), source: "LM Studio", external: true, requireMagic: true})
			}
			// Hugging Face cache
			if env := strings.TrimSpace(os.Getenv("HF_HUB_CACHE")); filepath.IsAbs(env) {
				add(scanRoot{dir: env, source: "Hugging Face", external: true, hfCache: true, requireMagic: true})
			}
			if env := strings.TrimSpace(os.Getenv("HF_HOME")); filepath.IsAbs(env) {
				add(scanRoot{dir: filepath.Join(env, "hub"), source: "Hugging Face", external: true, hfCache: true, requireMagic: true})
			}
			add(scanRoot{dir: filepath.Join(home, ".cache", "huggingface", "hub"), source: "Hugging Face", external: true, hfCache: true, requireMagic: true})
			if runtime.GOOS == "darwin" {
				add(scanRoot{dir: filepath.Join(home, "Library", "Caches", "huggingface", "hub"), source: "Hugging Face", external: true, hfCache: true, requireMagic: true})
			}
			// llama.cpp cache
			if env := strings.TrimSpace(os.Getenv("LLAMA_CACHE")); filepath.IsAbs(env) {
				add(scanRoot{dir: env, source: "llama.cpp", external: true, requireMagic: true})
			}
			if runtime.GOOS == "darwin" {
				add(scanRoot{dir: filepath.Join(home, "Library", "Caches", "llama.cpp"), source: "llama.cpp", external: true, requireMagic: true})
			} else {
				add(scanRoot{dir: filepath.Join(home, ".cache", "llama.cpp"), source: "llama.cpp", external: true, requireMagic: true})
			}
		}
	}
	// 3. SpareQueue's own model_folder is scanned first with a separate budget in discoverModels.
	return roots
}

func discoverModels(w config.Worker, stateDir string, available, vram int64) []Model {
	deadline := time.Now().Add(discoverDeadline)
	entriesLeft := discoverMaxEntries
	var choices []Model
	seenReal := map[string]bool{}
	seenPaths := map[string]bool{}

	selectedReal := w.Model
	if r, err := filepath.EvalSymlinks(w.Model); err == nil {
		selectedReal = r
	}

	addCandidate := func(path, source string, external, hfCache, requireMagic bool) {
		if seenPaths[path] {
			return
		}
		base := filepath.Base(path)
		if !strings.HasSuffix(strings.ToLower(base), ".gguf") || skipAuxiliaryGGUF(base) {
			return
		}
		name := ModelName(base)
		if !llm.ValidModel(name) {
			return
		}
		mounts, err := (sandbox.Spec{Model: path}).ModelMounts()
		if err != nil {
			return
		}
		if !hfCache {
			for _, m := range mounts {
				if m.Source != m.Target {
					return
				}
			}
		}
		if seenReal[mounts[0].Source] {
			return
		}
		var totalSize int64
		for _, m := range mounts {
			info, err := os.Stat(m.Source)
			if err != nil || !info.Mode().IsRegular() {
				return
			}
			if requireMagic && !hasGGUFMagic(m.Source) {
				return
			}
			totalSize += info.Size()
		}
		for _, m := range mounts {
			seenPaths[m.Target] = true
			seenReal[m.Source] = true
		}
		m := Model{
			Name:      name,
			Path:      mounts[0].Target,
			Source:    source,
			External:  external,
			SizeBytes: totalSize,
			Selected:  path == w.Model || mounts[0].Target == w.Model || mounts[0].Source == selectedReal,
		}
		if vram > 0 {
			if m.SizeBytes > 0 && m.SizeBytes <= vram {
				m.Fits = true
			} else if m.SizeBytes > 0 && m.SizeBytes <= available {
				m.Fits = true
				m.Slow = true
			}
		} else {
			m.Fits = m.SizeBytes > 0 && m.SizeBytes <= available
		}
		choices = append(choices, m)
	}

	// 1. Currently configured model file first so it is never hidden by large caches.
	if w.Model != "" {
		isExt := filepath.Dir(w.Model) != modelFolder(w)
		srcLabel := "SpareQueue"
		if isExt {
			srcLabel = shortPlace(filepath.Dir(w.Model))
		}
		addCandidate(w.Model, srcLabel, isExt, true, false)
	}
	// 2. SpareQueue's own model_folder with its own separate budget.
	if mf := modelFolder(w); mf != "" {
		if realMF, err := filepath.EvalSymlinks(mf); err == nil {
			mf = realMF
		}
		ownLeft := discoverMaxEntries
		ownDeadline := time.Now().Add(discoverDeadline)
		scanDir(scanRoot{dir: mf, source: "SpareQueue", external: false, requireMagic: false, flat: true}, mf, 0, ownDeadline, &ownLeft, addCandidate)
	}
	// 3. Explicitly added single files (allow HF cache blob symlinks).
	if saved, err := LoadSources(stateDir); err == nil {
		for _, f := range saved.Files {
			addCandidate(f, shortPlace(filepath.Dir(f)), true, true, true)
		}
	}
	// 4. External caches with a separate budget.
	for _, root := range knownScanRoots(w, stateDir) {
		if time.Now().After(deadline) || entriesLeft <= 0 {
			break
		}
		scanDir(root, root.dir, 0, deadline, &entriesLeft, addCandidate)
	}

	// If two models share the same Name, populate Place to disambiguate both.
	counts := map[string]int{}
	for _, m := range choices {
		counts[m.Name]++
	}
	for i := range choices {
		if counts[choices[i].Name] > 1 {
			choices[i].Place = modelPlace(choices[i])
		}
	}

	// Existing models come first, then alphabetical by name.
	slices.SortStableFunc(choices, func(a, b Model) int {
		if a.External != b.External {
			if a.External {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
	return choices
}

func scanDir(root scanRoot, dir string, depth int, deadline time.Time, left *int, onFile func(path, source string, external, hfCache, requireMagic bool)) {
	if depth > discoverMaxDepth || *left <= 0 || time.Now().After(deadline) {
		return
	}
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	for *left > 0 && !time.Now().After(deadline) {
		batch := min(256, *left)
		entries, err := f.ReadDir(batch)
		for _, e := range entries {
			if *left <= 0 || time.Now().After(deadline) {
				return
			}
			*left--
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			full := filepath.Join(dir, name)
			typ := e.Type()
			if typ.IsDir() {
				if root.flat || (root.hfCache && name == "blobs") {
					continue
				}
				scanDir(root, full, depth+1, deadline, left, onFile)
				continue
			}
			// Never follow directory symlinks; only regular files, or HF cache blob symlinks for .gguf files.
			if typ.IsRegular() || (root.hfCache && typ&os.ModeSymlink != 0) {
				if strings.HasSuffix(strings.ToLower(name), ".gguf") {
					onFile(full, root.source, root.external, root.hfCache, root.requireMagic)
				}
			}
		}
		if err != nil {
			return
		}
	}
}
