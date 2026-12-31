package queue

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitFixture(t *testing.T, repo string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func writeGitFile(t *testing.T, dir, gitDir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+gitDir+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRejectExternalGitDir(t *testing.T) {
	other, repo := testRepo(t), t.TempDir()
	writeGitFile(t, repo, filepath.Join(other, ".git"))
	if err := checkGitDir(t.Context(), repo); err == nil {
		t.Error("accepted an unrelated repository")
	}
	if err := os.Symlink(filepath.Join(other, ".git"), filepath.Join(repo, "metadata")); err != nil {
		t.Fatal(err)
	}
	writeGitFile(t, repo, "metadata")
	if err := checkGitDir(t.Context(), repo); err == nil {
		t.Error("accepted a link to unrelated metadata")
	}
}

func TestLinkedWorktreeGitDir(t *testing.T) {
	repo, dir := testRepo(t), filepath.Join(t.TempDir(), "linked")
	gitFixture(t, repo, "worktree", "add", "--detach", "--no-checkout", dir)
	if err := checkGitDir(t.Context(), dir); err != nil {
		t.Fatalf("linked worktree: %v", err)
	}
	copyDir := t.TempDir()
	writeGitFile(t, copyDir, filepath.Join(repo, ".git", "worktrees", "linked"))
	if err := checkGitDir(t.Context(), copyDir); err == nil {
		t.Error("accepted a different linked worktree")
	}
	if err := os.WriteFile(filepath.Join(repo, ".git", "objects", "info", "alternates"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkGitDir(t.Context(), dir); err == nil {
		t.Error("accepted alternates in the linked worktree's shared directory")
	}
}

func TestSubmoduleGitDir(t *testing.T) {
	repo := testRepo(t)
	gitFixture(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "--name", "nested", testRepo(t), "lib")
	if err := checkGitDir(t.Context(), filepath.Join(repo, "lib")); err != nil {
		t.Fatalf("submodule: %v", err)
	}
	copyDir := t.TempDir()
	writeGitFile(t, copyDir, filepath.Join(repo, ".git", "modules", "nested"))
	if err := checkGitDir(t.Context(), copyDir); err == nil {
		t.Error("accepted a submodule outside the superproject")
	}
	writeGitFile(t, filepath.Join(repo, "dir"), filepath.Join(repo, ".git", "modules", "nested"))
	if err := checkGitDir(t.Context(), filepath.Join(repo, "dir")); err == nil {
		t.Error("accepted a different submodule's metadata")
	}
}

func TestLocalGitDir(t *testing.T) {
	repo := testRepo(t)
	if err := os.Rename(filepath.Join(repo, ".git"), filepath.Join(repo, "metadata")); err != nil {
		t.Fatal(err)
	}
	writeGitFile(t, repo, "metadata")
	for _, dir := range []string{repo, filepath.Join(repo, "dir")} {
		if err := checkGitDir(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRejectGitLinks(t *testing.T) {
	for _, name := range []string{"objects", "refs", "packed-refs"} {
		other, repo := testRepo(t), testRepo(t)
		gitFixture(t, other, "pack-refs", "--all")
		path := filepath.Join(repo, ".git", name)
		if err := os.RemoveAll(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(other, ".git", name), path); err != nil {
			t.Fatal(err)
		}
		if err := checkGitDir(t.Context(), repo); err == nil {
			t.Errorf("accepted a link from %s to another repository", name)
		}
	}
	repo := testRepo(t)
	if err := os.Symlink("config", filepath.Join(repo, ".git", "own-link")); err != nil {
		t.Fatal(err)
	}
	if err := checkGitDir(t.Context(), repo); err != nil {
		t.Errorf("refused a link inside the repository: %v", err)
	}
}
