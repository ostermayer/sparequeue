package queue

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// A .git file alone cannot authorize exporting another repository.
func checkGitDir(ctx context.Context, repo string) error {
	// Refuse a FIFO, device, or escaping symlink in a local .git folder before running git.
	if err := checkLocalGitBeforeExec(repo); err != nil {
		return err
	}
	dir, err := gitPath(ctx, repo, "--absolute-git-dir")
	if err != nil {
		return err
	}
	root, err := repoRoot(repo, dir)
	if err != nil {
		return err
	}
	common := dir
	if _, err := os.Lstat(filepath.Join(dir, "commondir")); !errors.Is(err, os.ErrNotExist) {
		common, err = gitPath(ctx, repo, "--path-format=absolute", "--git-common-dir")
		if err != nil {
			return err
		}
	}
	if !inside(root, dir) || !inside(root, common) {
		if !linkedWorktree(root, dir, common) && !(common == dir && submodule(ctx, root, dir)) {
			return errors.New("the Git directory is outside the repository")
		}
	}
	if err := checkGitLinks(common); err != nil {
		return err
	}
	if !inside(common, dir) {
		if err := checkGitLinks(dir); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(common, "objects", "info", "alternates")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("repository uses git object alternates, which are not allowed")
	}
	return nil
}

// checkLocalGitBeforeExec walks up from repo to check a local .git folder before the first git command.
func checkLocalGitBeforeExec(repo string) error {
	cur, err := filepath.Abs(repo)
	if err != nil {
		return err
	}
	if real, err := filepath.EvalSymlinks(cur); err == nil {
		cur = real
	}
	for {
		dotGit := filepath.Join(cur, ".git")
		info, err := os.Lstat(dotGit)
		if err == nil {
			if info.Mode()&(fs.ModeNamedPipe|fs.ModeDevice) != 0 {
				return errors.New("the Git directory contains a special file")
			}
			if info.IsDir() {
				return checkGitLinks(dotGit)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return nil
		}
		cur = parent
	}
}

// A link inside the Git directory could lead to the objects of another repository.
func checkGitLinks(dir string) error {
	return filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&(fs.ModeNamedPipe|fs.ModeDevice) != 0 {
			return errors.New("the Git directory contains a special file")
		}
		if entry.Type()&fs.ModeSymlink == 0 {
			return nil
		}
		target, err := filepath.EvalSymlinks(path)
		if err != nil || !inside(dir, target) {
			return errors.New("the Git directory contains a link to another folder")
		}
		return nil
	})
}

func gitPath(ctx context.Context, repo string, flags ...string) (string, error) {
	out, err := gitLimited(ctx, repo, 4096, append([]string{"rev-parse"}, flags...)...)
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(string(out), "\n")
	if !filepath.IsAbs(path) {
		return "", errors.New("missing Git path")
	}
	return filepath.EvalSymlinks(path)
}

// Find the marker from the submitted folder, without trusting a redirected core.worktree.
func repoRoot(repo, dir string) (string, error) {
	path, err := filepath.EvalSymlinks(repo)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for root != dir {
		if _, err := os.Lstat(filepath.Join(root, ".git")); !errors.Is(err, os.ErrNotExist) {
			return root, err
		}
		if filepath.Dir(root) == root {
			return "", errors.New("missing Git directory")
		}
		root = filepath.Dir(root)
	}
	return root, nil
}

func inside(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && filepath.IsLocal(rel)
}

func linkedWorktree(root, dir, common string) bool {
	if filepath.Dir(dir) != filepath.Join(common, "worktrees") {
		return false
	}
	path := filepath.Join(dir, "gitdir")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	back := strings.TrimSuffix(string(data), "\n")
	if !filepath.IsAbs(back) {
		back = filepath.Join(dir, back)
	}
	back, err = filepath.EvalSymlinks(back)
	return err == nil && back == filepath.Join(root, ".git")
}

func submodule(ctx context.Context, root, dir string) bool {
	parent, err := gitPath(ctx, root, "--show-superproject-working-tree")
	if err != nil || parent == root || !inside(parent, root) {
		return false
	}
	metadata, err := gitPath(ctx, parent, "--absolute-git-dir")
	if err != nil || !inside(filepath.Join(metadata, "modules"), dir) {
		return false
	}
	worktree, err := gitPath(ctx, root, "--show-toplevel")
	return err == nil && worktree == root
}
