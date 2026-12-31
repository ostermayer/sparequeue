package sandbox

import (
	"debug/macho"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// singleLlamaFiles reports whether the sandbox must mount individual server/library
// files instead of the whole Spec.Llama folder (auto-discovered servers and shared bin dirs).
func (s Spec) singleLlamaFiles() bool {
	return s.LlamaSingleFiles || isSharedBinDir(s.Llama)
}

// llamaSiblingLibs returns regular files (and symlinks to regular files) matching
// libggml*, libllama*, or libmtmd* in dir or ../lib.
func llamaSiblingLibs(dir string) []string {
	if dir == "" {
		return nil
	}
	clean := filepath.Clean(dir)
	dirs := []string{clean}
	if parentLib := filepath.Join(filepath.Dir(clean), "lib"); parentLib != clean {
		dirs = append(dirs, parentLib)
	}
	seen := map[string]bool{}
	for _, d := range dirs {
		for _, pat := range []string{"libggml*", "libllama*", "libmtmd*"} {
			matches, _ := filepath.Glob(filepath.Join(d, pat))
			for _, m := range matches {
				addRegularOrLink(m, seen)
			}
		}
	}
	return sortedKeys(seen)
}

func addRegularOrLink(path string, seen map[string]bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	seen[path] = true
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		if rinfo, err := os.Stat(resolved); err == nil && rinfo.Mode().IsRegular() {
			seen[resolved] = true
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// macLlamaFiles lists the exact literal paths to allow on macOS when singleLlamaFiles is true.
func (s Spec) macLlamaFiles() []string {
	seen := map[string]bool{}
	server := s.Server()
	if server != "" {
		seen[server] = true
		addRegularOrLink(server, seen)
	}
	for _, p := range llamaSiblingLibs(s.Llama) {
		seen[p] = true
	}
	for _, p := range sortedKeys(seen) {
		inspectMachO(p, s.Llama, seen, map[string]bool{})
	}
	return sortedKeys(seen)
}

func inspectMachO(path, serverDir string, out, visited map[string]bool) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return
	}
	if visited[resolved] {
		return
	}
	visited[resolved] = true
	for _, mf := range openMachOFiles(resolved) {
		inspectMachOSlice(mf, resolved, serverDir, out, visited)
	}
}

func openMachOFiles(path string) []*macho.File {
	if f, err := macho.Open(path); err == nil {
		return []*macho.File{f}
	}
	fat, err := macho.OpenFat(path)
	if err != nil {
		return nil
	}
	files := make([]*macho.File, 0, len(fat.Arches))
	for _, arch := range fat.Arches {
		files = append(files, arch.File)
	}
	return files
}

func inspectMachOSlice(mf *macho.File, binPath, serverDir string, out, visited map[string]bool) {
	defer mf.Close()
	rpaths := machORpaths(mf, binPath, serverDir)
	libs, err := mf.ImportedLibraries()
	if err != nil {
		return
	}
	for _, lib := range libs {
		for _, cand := range resolveMachOLib(lib, binPath, serverDir, rpaths) {
			if strings.HasPrefix(cand, "/System/") || strings.HasPrefix(cand, "/usr/lib/") {
				continue
			}
			info, err := os.Stat(cand)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			addRegularOrLink(cand, out)
			inspectMachO(cand, serverDir, out, visited)
			break
		}
	}
}

func machORpaths(mf *macho.File, binPath, serverDir string) []string {
	loaderDir := filepath.Dir(binPath)
	var out []string
	for _, load := range mf.Loads {
		rp, ok := load.(*macho.Rpath)
		if !ok || rp.Path == "" {
			continue
		}
		dir := expandMachOTokens(rp.Path, loaderDir, serverDir)
		if filepath.IsAbs(dir) {
			out = append(out, filepath.Clean(dir))
		}
	}
	parentLib := filepath.Join(filepath.Dir(filepath.Clean(serverDir)), "lib")
	return append(out, filepath.Clean(serverDir), parentLib)
}

func expandMachOTokens(raw, loaderDir, serverDir string) string {
	return strings.NewReplacer("@loader_path", loaderDir, "@executable_path", serverDir).Replace(raw)
}

func resolveMachOLib(lib, binPath, serverDir string, rpaths []string) []string {
	loaderDir := filepath.Dir(binPath)
	if rest, ok := strings.CutPrefix(lib, "@rpath/"); ok {
		out := make([]string, 0, len(rpaths))
		for _, rp := range rpaths {
			out = append(out, filepath.Join(rp, rest))
		}
		return out
	}
	p := expandMachOTokens(lib, loaderDir, serverDir)
	if filepath.IsAbs(p) {
		return []string{filepath.Clean(p)}
	}
	return nil
}
