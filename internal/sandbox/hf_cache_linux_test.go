package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestHFCacheSplitBlobMountsAndEscapeRejection(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(base, "hub", "models--org--demo")
	blobsDir := filepath.Join(repoDir, "blobs")
	snapDir := filepath.Join(repoDir, "snapshots", "rev1")
	for _, d := range []string{blobsDir, snapDir, filepath.Join(base, "llama"), filepath.Join(base, "run")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	blob1 := filepath.Join(blobsDir, "sha1")
	blob2 := filepath.Join(blobsDir, "sha2")
	secret := filepath.Join(base, "secret.gguf")
	for _, f := range []string{blob1, blob2, secret, filepath.Join(base, "llama", "llama-server"), filepath.Join(base, "run", "key")} {
		if err := os.WriteFile(f, []byte("GGUFdata"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	part1 := filepath.Join(snapDir, "demo-00001-of-00002.gguf")
	part2 := filepath.Join(snapDir, "demo-00002-of-00002.gguf")
	if err := os.Symlink("../../blobs/sha1", part1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../blobs/sha2", part2); err != nil {
		t.Fatal(err)
	}

	spec := Spec{
		Llama:   filepath.Join(base, "llama"),
		Model:   part1,
		Key:     filepath.Join(base, "run", "key"),
		Socket:  filepath.Join(base, "run", "llama.sock"),
		Scratch: filepath.Join(base, "run", "scratch"),
	}
	resolved, err := spec.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Model != part1 {
		t.Fatalf("Resolve lost HF shard name: got %q want %q", resolved.Model, part1)
	}
	mounts, err := resolved.ModelMounts()
	if err != nil || len(mounts) != 2 {
		t.Fatalf("ModelMounts=%+v err=%v", mounts, err)
	}
	if mounts[0].Source != blob1 || mounts[0].Target != part1 || mounts[1].Source != blob2 || mounts[1].Target != part2 {
		t.Fatalf("unexpected mounts: %+v", mounts)
	}

	// Verify Linux bwrap binds ONLY each blob onto its exact shard name, never blobsDir or snapDir.
	if runtime.GOOS == "linux" {
		flags, err := bwrapFlags(resolved, nil)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(flags, blobsDir) || slices.Contains(flags, snapDir) {
			t.Fatalf("bwrap mounted whole folder instead of model files: %v", flags)
		}
		found1, found2 := false, false
		for i := 0; i+2 < len(flags); i++ {
			if flags[i] == "--ro-bind" && flags[i+1] == blob1 && flags[i+2] == part1 {
				found1 = true
			}
			if flags[i] == "--ro-bind" && flags[i+1] == blob2 && flags[i+2] == part2 {
				found2 = true
			}
		}
		if !found1 || !found2 {
			t.Fatalf("missing shard blob ro-binds in %v", flags)
		}
	}

	// Escaping symlink outside repo/blobs MUST be refused.
	_ = os.Remove(part2)
	if err := os.Symlink(secret, part2); err != nil {
		t.Fatal(err)
	}
	if _, err := resolved.ModelMounts(); err == nil {
		t.Fatal("accepted escaping symlink outside HF blobs")
	}
}
