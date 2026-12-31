//go:build linux

package queue

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRefusesFIFOInLocalGitDirBeforeRunningGit(t *testing.T) {
	repo := t.TempDir()
	gitDir := filepath.Join(repo, ".git")
	if err := os.MkdirAll(gitDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// A FIFO at .git/HEAD would block git rev-parse indefinitely unless checkGitLinks runs first!
	if err := syscall.Mkfifo(filepath.Join(gitDir, "HEAD"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	start := time.Now()
	err := checkGitDir(ctx, repo)
	elapsed := time.Since(start)
	if err == nil || !strings.Contains(err.Error(), "special file") {
		t.Fatalf("checkGitDir with FIFO .git/HEAD: err=%v (elapsed=%v), want special file error", err, elapsed)
	}
	if elapsed > time.Second {
		t.Fatalf("checkGitDir took %v (likely blocked on git before checking .git)", elapsed)
	}
}
