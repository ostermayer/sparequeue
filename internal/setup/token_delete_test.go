package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteVerifiedRemovesPartOneLast(t *testing.T) {
	dir := t.TempDir()
	dlDir := filepath.Join(dir, ".sparequeue-downloads")
	if err := os.MkdirAll(dlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	p1 := filepath.Join(dir, "split-00001-of-00002.gguf")
	p2 := filepath.Join(dir, "split-00002-of-00002.gguf")
	for _, p := range []string{p1, p2} {
		if err := os.WriteFile(p, []byte("GGUF1234"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(p, filepath.Join(dlDir, filepath.Base(p))); err != nil {
			t.Fatal(err)
		}
	}
	parts, infos, err := VerifyRemove(t.Context(), dir, "split-00001-of-00002")
	if err != nil {
		t.Fatal(err)
	}
	// Replace p2's metadata entry with a non-empty directory so removing p2's metadata fails mid-way!
	// If part 2 is removed before part 1, part 1 must still exist when DeleteVerified returns an error.
	meta2 := receiptPath(dir, filepath.Base(p2))
	if err := os.MkdirAll(filepath.Join(meta2, "block"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := DeleteVerified(dir, parts, infos); err == nil {
		t.Fatal("expected DeleteVerified to fail on non-empty receipt dir")
	}
	if _, err := os.Stat(p1); err != nil {
		t.Fatalf("shard 1 was deleted before shard 2 finished removing: %v", err)
	}
	// The same command must finish a removal that stopped halfway.
	if err := os.RemoveAll(meta2); err != nil {
		t.Fatal(err)
	}
	parts, infos, err = VerifyRemove(t.Context(), dir, "split-00001-of-00002")
	if err != nil || len(parts) != 1 {
		t.Fatalf("second removal: parts=%v err=%v", parts, err)
	}
	if err := DeleteVerified(dir, parts, infos); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p1); !os.IsNotExist(err) {
		t.Fatalf("shard 1 is still there: %v", err)
	}
}

func TestResolveTokenUsesOpenOwnedMode0600AndLimit(t *testing.T) {
	t.Setenv("HF_TOKEN", "")
	state := t.TempDir()
	// Symlink must be rejected.
	target := filepath.Join(state, "other")
	if err := os.WriteFile(target, []byte("hf_secret_symlink\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokPath := filepath.Join(state, tokenFile)
	if err := os.Symlink(target, tokPath); err != nil {
		t.Fatal(err)
	}
	if got := ResolveToken(state); got != "" {
		t.Fatalf("ResolveToken followed symlink: %q", got)
	}
	_ = os.Remove(tokPath)

	// World/group-readable token file (0644) must be rejected.
	if err := os.WriteFile(tokPath, []byte("hf_world_readable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ResolveToken(state); got != "" {
		t.Fatalf("ResolveToken accepted mode 0644 token file: %q", got)
	}

	// Private 0600 token file works and is capped at 4096 bytes.
	if err := os.WriteFile(tokPath, []byte("hf_"+strings.Repeat("x", 5000)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tokPath, 0o600); err != nil {
		t.Fatal(err)
	}
	got := ResolveToken(state)
	if len(got) != 4096 {
		t.Fatalf("ResolveToken length = %d, want 4096 cap", len(got))
	}
}
