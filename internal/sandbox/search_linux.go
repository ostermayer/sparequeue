package sandbox

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func readRegular(path string) []byte {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(b) > 1<<20 {
		return nil
	}
	return b
}

// These are search locations. Only individual dependencies get a mount.
func (r *runtimeFiles) searchConfig(path string, seen map[string]bool) {
	if seen[path] || len(seen) >= 128 {
		return
	}
	seen[path] = true
	for line := range strings.Lines(string(readRegular(path))) {
		line, _, _ = strings.Cut(line, "#")
		line = strings.TrimSpace(line)
		if include, ok := strings.CutPrefix(line, "include "); ok {
			pattern := strings.TrimSpace(include)
			if !filepath.IsAbs(pattern) {
				pattern = filepath.Join(filepath.Dir(path), pattern)
			}
			files, _ := filepath.Glob(pattern)
			for _, name := range files {
				r.searchConfig(name, seen)
			}
			continue
		}
		for _, dir := range filepath.SplitList(line) {
			if filepath.IsAbs(dir) && !slices.Contains(r.dirs, dir) {
				r.dirs = append(r.dirs, filepath.Clean(dir))
			}
		}
	}
}

func (r *runtimeFiles) allowed(path string, search ...string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return false
		}
		real = path
	}
	// Distribution alternatives can end in a versioned subdirectory.
	// Keep the mount at file granularity even for a trusted system tree.
	for _, root := range r.system {
		if strings.HasPrefix(real, root+"/") {
			return true
		}
	}
	if storePath(real) {
		return true
	}
	for _, dirs := range [][]string{r.env, r.dirs, search} {
		for _, dir := range dirs {
			if !filepath.IsAbs(dir) {
				continue
			}
			if dir == filepath.Dir(real) {
				return true
			}
			if dir == filepath.Dir(path) {
				if target, err := filepath.EvalSymlinks(dir); err == nil && target == filepath.Dir(real) {
					return true
				}
			}
		}
	}
	return false
}
