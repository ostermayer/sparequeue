package sandbox

import (
	"debug/elf"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Inspect trusted executables as data. Running ldd on the host could execute
// the program. Keep the loader's exact names, including Nix and Guix paths.
type runtimeFiles struct {
	system      []string
	paths       map[string]bool
	dirs        []string
	env         []string
	storeLoader bool
	singleFiles bool
	serverDir   string
}

func newRuntimeSearch(llamaDir string, single bool) *runtimeFiles {
	var envDirs []string
	if llamaDir != "" {
		envDirs = []string{llamaDir, filepath.Join(llamaDir, "lib"), filepath.Join(llamaDir, "lib64")}
		if single {
			envDirs = []string{llamaDir, filepath.Join(filepath.Dir(filepath.Clean(llamaDir)), "lib")}
		}
	}
	r := &runtimeFiles{serverDir: llamaDir, singleFiles: single, paths: make(map[string]bool), env: envDirs}
	r.system = []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64", "/usr/local/lib", "/usr/local/lib64"}
	r.dirs = slices.Clone(r.system)
	for _, pattern := range []string{"/lib/*-linux-gnu", "/usr/lib/*-linux-gnu"} {
		dirs, _ := filepath.Glob(pattern)
		r.dirs = append(r.dirs, dirs...)
	}
	seen := map[string]bool{}
	r.searchConfig("/etc/ld.so.conf", seen)
	musl, _ := filepath.Glob("/etc/ld-musl-*.path")
	for _, path := range musl {
		r.searchConfig(path, seen)
	}
	return r
}

func runtimeFor(spec Spec, probes []string) *runtimeFiles {
	single := spec.singleLlamaFiles()
	r := newRuntimeSearch(spec.Llama, single)
	// A backend can be loaded by name, without a DT_NEEDED entry.
	if single {
		// Auto-discovered or shared-bin server: inspect only llama/ggml/mtmd libs, never unrelated siblings.
		for _, match := range llamaSiblingLibs(spec.Llama) {
			r.inspect(match, nil)
		}
		for _, dir := range r.dirs {
			for _, pat := range []string{"libggml*.so*", "libllama*.so*", "libmtmd*.so*"} {
				matches, _ := filepath.Glob(filepath.Join(dir, pat))
				for _, match := range matches {
					r.inspect(match, nil)
				}
			}
		}
	} else {
		for _, dir := range r.env {
			libs, _ := os.ReadDir(dir)
			for _, lib := range libs {
				info, err := lib.Info()
				if err == nil && !lib.IsDir() && (strings.Contains(lib.Name(), ".so") || info.Mode().Perm()&0111 != 0) {
					r.inspect(filepath.Join(dir, lib.Name()), nil)
				}
			}
		}
	}
	r.drivers()
	r.inspect(spec.Server(), nil)
	for _, program := range probes {
		r.inspect(program, nil)
	}
	return r
}

func (r *runtimeFiles) flags() []string {
	var paths []string
	for path := range r.paths {
		// A later mount of the server directory would hide this file.
		if !r.singleFiles && strings.HasPrefix(path, r.serverDir+"/") && r.serverDir != "" {
			if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
				continue
			}
		}
		paths = append(paths, path)
	}
	slices.Sort(paths)
	// Don't let a host GPU library directory override a store loader's own libc.
	dirs := r.env
	if !r.storeLoader {
		dirs = slices.Concat(dirs, r.dirs)
	}
	flags := []string{"--setenv", "LD_LIBRARY_PATH", strings.Join(dirs, ":")}
	for _, path := range paths {
		flags = append(flags, "--ro-bind", path, path)
	}
	return flags
}

func (r *runtimeFiles) inspect(path string, inherited []string) {
	if r.paths[path] {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return
	}
	if resolved != path {
		r.paths[path] = true
		r.inspect(resolved, inherited)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	r.paths[path] = true
	binary, err := elf.NewFile(file)
	if err != nil {
		// Some distributions package a small launcher with the server.
		var data [256]byte
		n, _ := file.ReadAt(data[:], 0)
		if line, _, _ := strings.Cut(string(data[:n]), "\n"); strings.HasPrefix(line, "#!") {
			fields := strings.Fields(line[2:])
			if len(fields) > 0 && filepath.IsAbs(fields[0]) && filepath.Clean(fields[0]) == fields[0] && (fields[0] == "/bin/sh" || fields[0] == "/bin/bash" || fields[0] == "/usr/bin/sh" || fields[0] == "/usr/bin/bash" ||
				storePath(fields[0]) || filepath.Dir(fields[0]) == filepath.Dir(path)) {
				r.inspect(fields[0], nil)
			}
		}
		return
	}
	var search []string
	for _, segment := range binary.Progs {
		if segment.Type != elf.PT_INTERP {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(segment.Open(), 4096))
		loader := strings.TrimRight(string(data), "\x00")
		if r.allowed(loader) {
			r.storeLoader = r.storeLoader || storePath(loader)
			r.inspect(loader, nil)
			search = append(search, filepath.Dir(loader))
		}
	}
	for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
		values, _ := binary.DynString(tag)
		for _, value := range values {
			for _, dir := range filepath.SplitList(value) {
				dir = strings.NewReplacer("$ORIGIN", filepath.Dir(path), "${ORIGIN}", filepath.Dir(path)).Replace(dir)
				search = append(search, filepath.Clean(dir))
			}
		}
	}
	search = append(search, inherited...)
	needed, _ := binary.ImportedLibraries()
	for _, name := range needed {
		r.library(name, search)
	}
}

func (r *runtimeFiles) findLibrary(name string, search []string) (string, bool) {
	if filepath.IsAbs(name) {
		if r.allowed(name, search...) {
			if info, err := os.Stat(name); err == nil && info.Mode().IsRegular() {
				return name, true
			}
		}
		return "", false
	}
	if filepath.Base(name) != name {
		return "", false
	}
	for _, dir := range slices.Concat(r.env, search, r.dirs) {
		path := filepath.Join(dir, name)
		if !r.allowed(path, search...) {
			continue
		}
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path, true
		}
	}
	return "", false
}

func (r *runtimeFiles) library(name string, search []string) {
	if path, ok := r.findLibrary(name, search); ok {
		r.inspect(path, search)
	}
}

// MissingLibraries checks ELF DT_NEEDED libraries of an installed server and its
// libggml/libllama/libmtmd files (or fixed library names when llamaDir is empty)
// using the sandbox's library search paths.
func MissingLibraries(llamaDir string, fixed []string) []string {
	r := newRuntimeSearch(llamaDir, false)
	missing := map[string]bool{}
	if llamaDir == "" {
		for _, name := range fixed {
			if _, ok := r.findLibrary(name, nil); !ok {
				missing[name] = true
			}
		}
		return sortedKeys(missing)
	}
	visited := map[string]bool{}
	var walk func(path string, inherited []string)
	walk = func(path string, inherited []string) {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || visited[resolved] {
			return
		}
		visited[resolved] = true
		f, err := os.Open(resolved)
		if err != nil {
			return
		}
		defer f.Close()
		bin, err := elf.NewFile(f)
		if err != nil {
			return
		}
		var search []string
		for _, tag := range []elf.DynTag{elf.DT_RPATH, elf.DT_RUNPATH} {
			values, _ := bin.DynString(tag)
			for _, value := range values {
				for _, dir := range filepath.SplitList(value) {
					dir = strings.NewReplacer("$ORIGIN", filepath.Dir(resolved), "${ORIGIN}", filepath.Dir(resolved)).Replace(dir)
					search = append(search, filepath.Clean(dir))
				}
			}
		}
		search = append(search, inherited...)
		needed, _ := bin.ImportedLibraries()
		for _, name := range needed {
			if found, ok := r.findLibrary(name, search); ok {
				walk(found, search)
			} else {
				missing[name] = true
			}
		}
	}
	targets := []string{filepath.Join(llamaDir, "llama-server")}
	for _, dir := range r.env {
		for _, pat := range []string{"libggml*", "libllama*", "libmtmd*"} {
			matches, _ := filepath.Glob(filepath.Join(dir, pat))
			targets = append(targets, matches...)
		}
	}
	for _, t := range targets {
		walk(t, nil)
	}
	return sortedKeys(missing)
}

func storePath(path string) bool {
	return strings.HasPrefix(path, "/nix/store/") || strings.HasPrefix(path, "/gnu/store/")
}
