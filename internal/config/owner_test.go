package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOnlyDirectRegularFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	if err := os.WriteFile(p, []byte(`{"hub":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p, p+".link"); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p + ".link"); err == nil {
		t.Fatal("loaded link")
	}
}
