package worker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestSharedMemoryIsNoCard(t *testing.T) {
	drm := t.TempDir()
	card := func(name, vram string, format byte) {
		dir := filepath.Join(drm, name, "device")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string][]byte{"mem_info_vram_total": []byte(vram), "gpu_metrics": {8, 1, format, 0}} {
			if err := os.WriteFile(filepath.Join(dir, file), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	card("card0", "4294967296\n", 3)
	if got := readAMDVram(drm); got != 0 {
		t.Fatalf("shared memory counted as a card: %d", got)
	}
	card("card1", "2147483648\n", 1)
	if got := readAMDVram(drm); got != 2<<30 {
		t.Fatalf("separate card: %d", got)
	}
}

func TestNoStartDuringModelTest(t *testing.T) {
	c := &control{setup: &setup.Progress{Active: true, Phase: "testing"}}
	_, err := c.action(t.Context(), "/available", func(v any) error {
		return json.Unmarshal([]byte(`{"Available":true}`), v)
	})
	if err == nil || !strings.Contains(err.Error(), "model test") {
		t.Fatal(err)
	}
}
