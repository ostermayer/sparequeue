package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestExistingModelDiscoveryFiltersSourcesAndPrivacy(t *testing.T) {
	home := realTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("HF_HOME", "")
	t.Setenv("HF_HUB_CACHE", "")
	t.Setenv("LLAMA_CACHE", "")

	stateDir := filepath.Join(home, "state")
	modelDir := filepath.Join(stateDir, "models")
	lmsDir := filepath.Join(home, ".lmstudio", "models", "org", "repo")
	hfRepo := filepath.Join(home, ".cache", "huggingface", "hub", "models--org--split")
	hfBlobs := filepath.Join(hfRepo, "blobs")
	hfSnap := filepath.Join(hfRepo, "snapshots", "abc")
	llamaCache := filepath.Join(home, ".cache", "llama.cpp")
	if runtime.GOOS == "darwin" {
		llamaCache = filepath.Join(home, "Library", "Caches", "llama.cpp")
	}
	extraFolder := filepath.Join(home, "custom-models")
	randomHome := filepath.Join(home, "Documents")

	for _, d := range []string{modelDir, lmsDir, hfBlobs, hfSnap, llamaCache, extraFolder, randomHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeGGUF := func(path string, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Valid GGUF files in LM Studio, HF cache (split blob links), llama.cpp cache, SpareQueue folder.
	writeGGUF(filepath.Join(lmsDir, "shared-model.gguf"), "GGUF-lms")
	writeGGUF(filepath.Join(lmsDir, "not-a-gguf.gguf"), "NOPE1234")
	// Auxiliary files must be skipped.
	writeGGUF(filepath.Join(lmsDir, "nomic-embed-text-v1.5.gguf"), "GGUF-emb")
	writeGGUF(filepath.Join(lmsDir, "mmproj-model-f16.gguf"), "GGUF-mm")
	writeGGUF(filepath.Join(lmsDir, "mtp-draft-q4.gguf"), "GGUF-mtp")
	// Random folder in $HOME must NOT be searched.
	writeGGUF(filepath.Join(randomHome, "unscanned-secret.gguf"), "GGUF-home")
	// Escaping symlink inside LM Studio must NOT be followed.
	if err := os.Symlink(filepath.Join(randomHome, "unscanned-secret.gguf"), filepath.Join(lmsDir, "escape.gguf")); err != nil {
		t.Fatal(err)
	}
	// HF cache split model symlinks -> blobs.
	writeGGUF(filepath.Join(hfBlobs, "b1"), "GGUF-part1")
	writeGGUF(filepath.Join(hfBlobs, "b2"), "GGUF-part2")
	_ = os.Symlink("../../blobs/b1", filepath.Join(hfSnap, "hf-split-00001-of-00002.gguf"))
	_ = os.Symlink("../../blobs/b2", filepath.Join(hfSnap, "hf-split-00002-of-00002.gguf"))
	// Same name "shared-model" in llama.cpp cache too -> both shown with distinct Place.
	writeGGUF(filepath.Join(llamaCache, "shared-model.gguf"), "GGUF-llama")
	// SpareQueue's own model folder.
	writeGGUF(filepath.Join(modelDir, "own-model.gguf"), "GGUF-own")
	// User-added extra folder & single file without config file.
	writeGGUF(filepath.Join(extraFolder, "added-folder-model.gguf"), "GGUF-folder")
	if isDir, _, err := AddModelSource(stateDir, extraFolder); err != nil || !isDir {
		t.Fatalf("AddModelSource folder: isDir=%t err=%v", isDir, err)
	}

	cfg := config.Worker{Name: "w1", ModelFolder: modelDir, LlamaFolder: filepath.Join(stateDir, "llama")}
	got := discoverModels(cfg, stateDir, 1<<30, 0)

	names := map[string][]Model{}
	for _, m := range got {
		names[m.Name] = append(names[m.Name], m)
	}
	for _, forbidden := range []string{"not-a-gguf", "nomic-embed-text-v1.5", "mmproj-model-f16", "mtp-draft-q4", "unscanned-secret", "escape"} {
		if len(names[forbidden]) > 0 {
			t.Fatalf("should have skipped %s, got %+v", forbidden, names[forbidden])
		}
	}
	for _, want := range []string{"shared-model", "hf-split-00001-of-00002", "own-model", "added-folder-model"} {
		if len(names[want]) == 0 {
			t.Fatalf("missing discovered model %s in %+v", want, got)
		}
	}
	// Both shared-model copies present with non-empty, distinct Place.
	if len(names["shared-model"]) != 2 || names["shared-model"][0].Place == "" || names["shared-model"][0].Place == names["shared-model"][1].Place {
		t.Fatalf("expected 2 distinct shared-model entries with Place, got %+v", names["shared-model"])
	}
	// Existing models come first before SpareQueue's own model.
	if !got[0].External {
		t.Fatalf("expected existing model first, got %+v", got[0])
	}

	// Root guard skips external caches.
	origRoot := isRootUser
	isRootUser = func() bool { return true }
	rootGot := discoverModels(cfg, stateDir, 1<<30, 0)
	isRootUser = origRoot
	for _, m := range rootGot {
		if m.Source == "LM Studio" || m.Source == "Hugging Face" || m.Source == "llama.cpp" {
			t.Fatalf("root scanned external cache: %+v", m)
		}
	}

	// removeModel refuses external model and leaves file untouched.
	ctrl := &control{worker: Worker{Config: cfg, Paths: config.Paths{State: stateDir}}}
	if err := ctrl.removeModel("added-folder-model"); err == nil || !strings.Contains(err.Error(), "did not download") {
		t.Fatalf("removeModel on external: %v", err)
	}
	if _, err := os.Stat(filepath.Join(extraFolder, "added-folder-model.gguf")); err != nil {
		t.Fatalf("external model deleted: %v", err)
	}

	// Missing selected model produces clear disappeared message.
	cfgMissing := cfg
	cfgMissing.Model = filepath.Join(extraFolder, "gone.gguf")
	steps := setupStepsFor(cfgMissing, stateDir, got)
	if !strings.Contains(strings.Join(steps, "\n"), "Select a model") {
		t.Fatalf("missing model steps=%v", steps)
	}

	// Hub-facing proxy /status exposes ONLY model name, never paths or other models.
	p := newProxy("shared-model", 1)
	p.set(llm.Available, "")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/status", nil))
	body := rec.Body.String()
	var st llm.Status
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Model != "shared-model" {
		t.Fatalf("proxy /status=%q err=%v", body, err)
	}
	if strings.Contains(body, home) || strings.Contains(body, "own-model") || strings.Contains(body, "hf-split") {
		t.Fatalf("proxy /status exposed path or other models: %s", body)
	}

	// Existing llama-server on PATH counts as present in setup.Inspect.
	binDir := filepath.Join(home, "existing-bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if dir, ok := setup.FindExistingServer(); !ok || dir != binDir {
		t.Fatalf("FindExistingServer=%q ok=%t", dir, ok)
	}
	// Existing llama-server on PATH is reported as ExistingLlama, and counts as present until it fails its test.
	plan := setup.Inspect(&config.Config{Worker: &cfg}, stateDir)
	if plan.NeedsLlama || plan.LlamaManual != "" || plan.ExistingLlama != binDir {
		t.Fatalf("Inspect with untested existing llama-server: NeedsLlama=%t Existing=%q", plan.NeedsLlama, plan.ExistingLlama)
	}
	if err := setup.NoteServerTest(stateDir, binDir, false); err != nil {
		t.Fatal(err)
	}
	plan = setup.Inspect(&config.Config{Worker: &cfg}, stateDir)
	if !plan.NeedsLlama || plan.ExistingLlama != binDir {
		t.Fatalf("Inspect with failed existing llama-server: NeedsLlama=%t Existing=%q", plan.NeedsLlama, plan.ExistingLlama)
	}
}
