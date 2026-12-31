package setup

import (
	"bytes"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/fetch"
)

func TestDownloadAndRemoveWithoutHardLinks(t *testing.T) {
	orig := linkFunc
	linkFunc = func(string, string) error { return syscall.EPERM }
	t.Cleanup(func() { linkFunc = orig })

	body := append([]byte("GGUF"), bytes.Repeat([]byte("z"), 48)...)
	sha := shaHex(body)
	rev := strings.Repeat("c", 40)
	c := testTLSClient(t, "", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/exfat":
			fmt.Fprintf(w, `{"sha":%q,"siblings":[{"rfilename":"tiny-Q4_K_M.gguf","size":%d,"lfs":{"sha256":%q,"size":%d}}]}`, rev, len(body), sha, len(body))
		case "/org/exfat/resolve/" + rev + "/tiny-Q4_K_M.gguf":
			w.Header().Set("ETag", `"e1"`)
			w.Write(body)
		default:
			http.NotFound(w, r)
		}
	})
	cat, err := Lookup(t.Context(), c, "https://huggingface.co/org/exfat/blob/main/tiny-Q4_K_M.gguf", Budget{RAM: 1 << 30})
	if err != nil || len(cat.Models) != 1 {
		t.Fatalf("Lookup: %+v %v", cat, err)
	}
	dir := t.TempDir()
	installed, err := Download(t.Context(), c, dir, cat, cat.Models[0], false, nil)
	if err != nil {
		t.Fatalf("Download without hard links: %v", err)
	}
	name := strings.TrimSuffix(filepath.Base(installed), ".gguf")
	// If user replaces the file with different bytes, Remove must refuse.
	modified := append([]byte("GGUF"), bytes.Repeat([]byte("x"), 48)...)
	if err := os.WriteFile(installed, modified, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir, name); err == nil {
		t.Fatal("Remove should refuse user-modified file on receipt-only disk")
	}
	// Restore original verified bytes: Remove must succeed and clean receipt.
	if err := os.WriteFile(installed, body, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(dir, name); err != nil {
		t.Fatalf("Remove with valid receipt failed: %v", err)
	}
	if _, err := os.Stat(receiptPath(dir, filepath.Base(installed))); !os.IsNotExist(err) {
		t.Fatalf("receipt file should be removed, err=%v", err)
	}
}

func TestTokenAndPlanHelpers(t *testing.T) {
	state := t.TempDir()
	t.Setenv("HF_TOKEN", "")
	if err := SaveToken(state, "hf_saved_token"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(state, tokenFile))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("token file mode: %v %v", info, err)
	}
	if got := ResolveToken(state); got != "hf_saved_token" {
		t.Fatalf("ResolveToken = %q", got)
	}
	t.Setenv("HF_TOKEN", "hf_env_override")
	if got := ResolveToken(state); got != "hf_env_override" {
		t.Fatalf("HF_TOKEN override = %q", got)
	}

	custom := t.TempDir()
	_ = os.WriteFile(filepath.Join(custom, "llama-server"), []byte("#!/bin/sh\n"), 0755)
	cfg := &config.Config{Worker: &config.Worker{LlamaFolder: custom}}
	plan := Inspect(cfg, state)
	if plan.NeedsLlama || plan.LlamaManual != "" {
		t.Fatalf("custom llama_folder should always win: %+v", plan)
	}
	if line := FormatProgress(Progress{Phase: "model", Detail: "qwen", Done: 5 << 20, Total: 10 << 20, Speed: 1 << 20, Started: time.Now()}); !strings.Contains(line, "50%") || !strings.Contains(line, "left") {
		t.Fatalf("unexpected progress format: %q", line)
	}
}

func TestReadableModelFilenameAndCollisionSuffix(t *testing.T) {
	dir := t.TempDir()
	cat := Catalog{Source: Source{ID: "org/repo"}, Revision: strings.Repeat("a", 40)}
	single := Model{Name: "qwen2.5-1.5b-instruct-q4_k_m.gguf", Files: []fetch.File{{Size: 10, SHA256: shaHex([]byte("GGUF123456"))}}}

	// No collision: readable name with no hash prefix or suffix.
	if got := modelName(dir, cat, single); got != "qwen2.5-1.5b-instruct-q4_k_m.gguf" {
		t.Fatalf("expected plain readable name, got %q", got)
	}

	// Collision with an existing different file: short 6-hex suffix before .gguf.
	if err := os.WriteFile(filepath.Join(dir, "qwen2.5-1.5b-instruct-q4_k_m.gguf"), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	got := modelName(dir, cat, single)
	if !strings.HasPrefix(got, "qwen2.5-1.5b-instruct-q4_k_m-") || !strings.HasSuffix(got, ".gguf") || len(got) != len("qwen2.5-1.5b-instruct-q4_k_m-123456.gguf") {
		t.Fatalf("expected short suffix on collision, got %q", got)
	}

	// Split model collision: keeps -00001-of-00002.gguf intact at the end for llama.cpp.
	splitModel := Model{
		Name:  "big-Q4_K_M-00001-of-00002.gguf",
		Files: []fetch.File{{Size: 10}, {Size: 10}},
	}
	if got := modelName(dir, cat, splitModel); got != "big-Q4_K_M-00001-of-00002.gguf" {
		t.Fatalf("expected plain split name, got %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "big-Q4_K_M-00001-of-00002.gguf"), []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	gotSplit := modelName(dir, cat, splitModel)
	if !strings.HasPrefix(gotSplit, "big-Q4_K_M-") || !strings.HasSuffix(gotSplit, "-00001-of-00002.gguf") {
		t.Fatalf("split collision must keep -00001-of-00002.gguf intact, got %q", gotSplit)
	}
}
