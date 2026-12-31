package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOwnServerAndModel(t *testing.T) {
	d := t.TempDir()
	if Managed(d, filepath.Join(d, "own")) {
		t.Fatal("custom folder treated as managed")
	}
	file := filepath.Join(d, "own.gguf")
	if err := os.WriteFile(file, []byte("GGUF"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(d, "own"); err == nil {
		t.Fatal("removed local model")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
}
