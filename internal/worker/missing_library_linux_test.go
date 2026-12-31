package worker

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

// Setup tests a new server only when it can start. Otherwise the test fails
// before setup asks for the missing system package.
func TestMissingLibraryComesBeforeTheTest(t *testing.T) {
	self, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	broken := bytes.ReplaceAll(self, []byte("\x00libc.so.6\x00"), []byte("\x00libq.so.6\x00"))
	if bytes.Equal(self, broken) {
		t.Skip("needs a dynamically linked test program")
	}
	state := t.TempDir()
	dir := setup.Installed(state)
	model := filepath.Join(state, "m.gguf")
	for path, data := range map[string][]byte{
		filepath.Join(dir, "llama-server"):        broken,
		filepath.Join(dir, ".sparequeue-release"): nil,
		model: []byte("GGUF1234"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	w := config.Worker{LlamaFolder: dir, Model: model}
	step := "Install the missing system library with sq setup."
	if canRunSandboxTest(w, state) || !slices.Contains(missing(w, state), step) {
		t.Fatalf("a missing library is not reported: %v", missing(w, state))
	}
	if err := os.WriteFile(filepath.Join(dir, "llama-server"), self, 0o700); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(missing(w, state), step) {
		t.Fatal("a complete server counts as incomplete")
	}
}
