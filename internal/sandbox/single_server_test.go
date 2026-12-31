package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltFoundOrSharedServerUsesLiteralRulesAndExcludesSecret(t *testing.T) {
	root := t.TempDir()
	parent := filepath.Join(root, "opt")
	foundDir := filepath.Join(parent, "found-llama")
	libDir := filepath.Join(parent, "lib")
	sharedBin := filepath.Join(root, "usr", "bin")
	for _, d := range []string{foundDir, libDir, sharedBin} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(foundDir, "llama-server"):       "bin",
		filepath.Join(foundDir, "libllama.dylib"):     "lib1",
		filepath.Join(foundDir, "libggml.dylib"):      "lib2",
		filepath.Join(foundDir, "libmtmd.dylib"):      "lib3",
		filepath.Join(foundDir, "secret.txt"):         "TOP-SECRET",
		filepath.Join(libDir, "libggml-cpu.dylib"):    "lib4",
		filepath.Join(libDir, "other-secret.txt"):     "OTHER-SECRET",
		filepath.Join(sharedBin, "llama-server"):      "bin",
		filepath.Join(sharedBin, "secret-in-bin.txt"): "BIN-SECRET",
	}
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	model := filepath.Join(root, "m.gguf")
	if err := os.WriteFile(model, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Auto-discovered server (even outside a "bin" folder): literal rules only, no subpath, no secret.
	spec := Spec{
		Llama:            foundDir,
		LlamaSingleFiles: true,
		Model:            model,
		Key:              filepath.Join(root, "key"),
		Socket:           filepath.Join(root, "sock", "llama.sock"),
		Scratch:          filepath.Join(root, "scratch"),
	}
	flags := seatbeltFlags(spec, []string{model}, spec.Server())
	joined := strings.Join(flags, "\n")
	if strings.Contains(joined, `(subpath (param "LLAMA"))`) {
		t.Fatalf("found server granted subpath access to whole folder:\n%s", joined)
	}
	for _, want := range []string{"llama-server", "libllama.dylib", "libggml.dylib", "libmtmd.dylib", "libggml-cpu.dylib"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("seatbelt flags missing expected server/lib %q:\n%s", want, joined)
		}
	}
	for _, forbid := range []string{"secret.txt", "other-secret.txt"} {
		if strings.Contains(joined, forbid) {
			t.Fatalf("seatbelt flags leaked %q:\n%s", forbid, joined)
		}
	}

	// Shared bin folder on macOS: also literal rules only, never subpath.
	sharedSpec := spec
	sharedSpec.Llama = sharedBin
	sharedSpec.LlamaSingleFiles = false
	sharedFlags := strings.Join(seatbeltFlags(sharedSpec, []string{model}, sharedSpec.Server()), "\n")
	if strings.Contains(sharedFlags, `(subpath (param "LLAMA"))`) || strings.Contains(sharedFlags, "secret-in-bin.txt") {
		t.Fatalf("shared bin folder on macOS leaked folder subpath or secret:\n%s", sharedFlags)
	}

	// Managed or user-set custom folder: whole folder subpath still allowed.
	customSpec := spec
	customSpec.LlamaSingleFiles = false
	customFlags := strings.Join(seatbeltFlags(customSpec, []string{model}, customSpec.Server()), "\n")
	if !strings.Contains(customFlags, `(subpath (param "LLAMA"))`) {
		t.Fatalf("user-set custom llama_folder lost subpath rule:\n%s", customFlags)
	}

	// Proof hashes mounted files only: changing secret.txt does NOT change proof; changing libllama DOES.
	fp1, err := Fingerprint(spec, nil)
	if err != nil {
		t.Fatalf("Fingerprint(1): %v", err)
	}
	if err := os.WriteFile(filepath.Join(foundDir, "secret.txt"), []byte("CHANGED-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	fp2, err := Fingerprint(spec, nil)
	if err != nil {
		t.Fatalf("Fingerprint(2): %v", err)
	}
	if fp1 != fp2 {
		t.Fatal("proof hashed unmounted sibling secret.txt")
	}
	if err := os.WriteFile(filepath.Join(foundDir, "libllama.dylib"), []byte("lib1-modified"), 0o600); err != nil {
		t.Fatal(err)
	}
	fp3, err := Fingerprint(spec, nil)
	if err != nil {
		t.Fatalf("Fingerprint(3): %v", err)
	}
	if fp3 == fp2 {
		t.Fatal("proof did not hash mounted libllama.dylib")
	}
}
