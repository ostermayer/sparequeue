//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxSandboxFoundServerCannotReadSiblingSecret(t *testing.T) {
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	root := t.TempDir()
	parent := filepath.Join(root, "opt")
	foundDir := filepath.Join(parent, "found-llama")
	libDir := filepath.Join(parent, "lib")
	sockDir := filepath.Join(root, "sock")
	for _, d := range []string{foundDir, libDir, sockDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	server := filepath.Join(foundDir, "llama-server")
	secret1 := filepath.Join(foundDir, "secret.txt")
	secret2 := filepath.Join(libDir, "secret2.txt")
	lib1 := filepath.Join(foundDir, "libllama.so")
	lib2 := filepath.Join(foundDir, "libmtmd.so")
	lib3 := filepath.Join(libDir, "libggml.so")
	script := "#!/bin/sh\n" +
		"test -r " + lib1 + " || exit 11\n" +
		"test -r " + lib2 + " || exit 12\n" +
		"test -r " + lib3 + " || exit 13\n" +
		"if test -r " + secret1 + "; then echo LEAKED1; exit 21; fi\n" +
		"if test -r " + secret2 + "; then echo LEAKED2; exit 22; fi\n" +
		"echo OK\n"
	for p, body := range map[string]string{
		server:  script,
		lib1:    "lib1",
		lib2:    "lib2",
		lib3:    "lib3",
		secret1: "TOP-SECRET-1",
		secret2: "TOP-SECRET-2",
	} {
		if err := os.WriteFile(p, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	model := filepath.Join(root, "m.gguf")
	key := filepath.Join(root, "key")
	if err := os.WriteFile(model, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("k"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec, err := (Spec{
		Llama:            foundDir,
		LlamaSingleFiles: true,
		Model:            model,
		Key:              key,
		Socket:           filepath.Join(sockDir, "llama.sock"),
		Scratch:          filepath.Join(root, "scratch"),
	}).Resolve()
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), spec, nil, spec.Server())
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "OK") {
		t.Fatalf("sandbox probe failed (err=%v): %s", err, string(out))
	}
}
