package worker

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestModelCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"HF_HUB_CACHE", "HF_HOME", "LLAMA_CACHE"} {
		t.Setenv(name, "")
	}
	state := t.TempDir()
	folder := filepath.Join(state, "models")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	add := func(name string) {
		if err := os.WriteFile(filepath.Join(folder, name), []byte("GGUF"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add("a.gguf")
	var cache modelCache
	w := config.Worker{ModelFolder: folder}
	if got := cache.get(w, state); len(got) != 1 {
		t.Fatalf("first search: %v", got)
	}
	searched := cache.at
	if cache.get(w, state); !cache.at.Equal(searched) {
		t.Error("searched again without a change")
	}
	beforeInfo, err := os.Stat(folder)
	if err != nil {
		t.Fatal(err)
	}
	add("b.gguf")
	// Advance mtime explicitly so coarse-resolution filesystems never miss the change.
	nextTime := beforeInfo.ModTime().Add(2 * time.Second)
	if err := os.Chtimes(folder, nextTime, nextTime); err != nil {
		t.Fatal(err)
	}
	if got := cache.get(w, state); len(got) != 2 {
		t.Errorf("a new model doesn't show: %v", got)
	}
}
