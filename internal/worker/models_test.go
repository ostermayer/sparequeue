package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestListedShardsAndSelection(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Worker{ModelFolder: dir, Model: filepath.Join(dir, "whole.gguf")}
	for _, name := range []string{"whole.gguf", "pair-00001-of-00002.gguf", "pair-00002-of-00002.gguf", "broken-00002-of-00002.gguf", "bad\nfile.gguf", "brief.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("one"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := models(cfg, 5)
	if len(got) != 2 || got[0].SizeBytes != 6 || got[0].Fits || !got[1].Selected || !got[1].Fits {
		t.Fatalf("%+v", got)
	}
}
