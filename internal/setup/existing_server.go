package setup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/ostermayer/sparequeue/internal/files"
)

// FindExistingServer looks for an already-installed llama-server on PATH or standard
// Homebrew/system locations, resolving symlinks so Homebrew Cellar or Nix store folders work.
func FindExistingServer() (string, bool) {
	candidates := []string{}
	if p, err := exec.LookPath("llama-server"); err == nil && p != "" {
		candidates = append(candidates, p)
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates, "/opt/homebrew/bin/llama-server", "/usr/local/bin/llama-server")
	} else if runtime.GOOS == "linux" {
		candidates = append(candidates, "/usr/bin/llama-server", "/usr/local/bin/llama-server")
	}
	for _, cand := range candidates {
		realPath, err := filepath.EvalSymlinks(cand)
		if err != nil {
			continue
		}
		info, err := os.Stat(realPath)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			continue
		}
		return filepath.Dir(realPath), true
	}
	return "", false
}

// failedServerFile names the found server that did not pass its last model test.
const failedServerFile = "server-failed"

// ServerFailed reports whether the found server in dir failed its last test.
// Only then does setup offer our own build.
func ServerFailed(state, dir string) bool {
	b, err := os.ReadFile(filepath.Join(state, failedServerFile))
	return err == nil && string(b) == dir
}

// NoteServerTest remembers the last test result of the found server in dir.
func NoteServerTest(state, dir string, passed bool) error {
	path := filepath.Join(state, failedServerFile)
	if !passed {
		return files.Write(path, []byte(dir))
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
