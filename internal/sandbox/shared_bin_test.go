package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSharedBinDir(t *testing.T) {
	root := t.TempDir()
	folder := func(name string, files ...string) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if err := os.WriteFile(filepath.Join(dir, file), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	release := []string{"llama-server", "libllama.so"}
	for i := range 100 {
		release = append(release, fmt.Sprintf("tool-%d", i))
	}
	for dir, want := range map[string]bool{
		folder("llama-b1", release...):                  false,
		folder("own/bin", "llama-server", "libggml.so"): false,
		folder("system/bin", "llama-server", "other"):   true,
	} {
		if got := isSharedBinDir(dir); got != want {
			t.Errorf("%s: %v", dir, got)
		}
	}
}
