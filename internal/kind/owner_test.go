package kind

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyOwnedFiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kind")
	if err := os.WriteFile(p, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0666); err != nil {
		t.Fatal(err)
	}
	if _, err := readFile(p); err == nil {
		t.Fatal("loaded writable file")
	}
}
