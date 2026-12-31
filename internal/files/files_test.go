package files

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestWriteReplacesAndLeavesNoTemporaryFile(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "state.json")
	for _, value := range []string{"one", "two"} {
		if err := WriteJSON(path, value); err != nil {
			t.Fatal(err)
		}
	}
	data, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	entries, _ := os.ReadDir(folder)
	if string(data) != "\"two\"\n" || info.Mode().Perm() != FileMode || len(entries) != 1 {
		t.Errorf("data %q, mode %v, %d entries", data, info.Mode(), len(entries))
	}
}

func TestLockIsExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(path); !errors.Is(err, ErrLocked) {
		t.Errorf("second lock: %v", err)
	}
	first.Close()
	second, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
}

func TestPrivateFolderRefusesALink(t *testing.T) {
	folder := t.TempDir()
	link := filepath.Join(folder, "link")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	if err := PrivateFolder(link); err == nil {
		t.Error("a link was accepted")
	}
	open := filepath.Join(folder, "open")
	_ = os.Mkdir(open, 0o755)
	if err := PrivateFolder(open); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(open); info.Mode().Perm() != FolderMode {
		t.Errorf("mode %v", info.Mode())
	}
}

func TestRemoveTreeDeletesLockedFoldersButNotLinkTargets(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	_ = os.WriteFile(outside, nil, 0o600)
	tree := filepath.Join(t.TempDir(), "tree")
	_ = os.MkdirAll(filepath.Join(tree, "locked", "deep"), 0o700)
	_ = os.Symlink(filepath.Dir(outside), filepath.Join(tree, "link"))
	_ = os.Chmod(filepath.Join(tree, "locked"), 0)
	if err := RemoveTree(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("the target of a link was deleted")
	}
}

// A concurrent fork inherits the open file description until exec, even
// with close-on-exec. Dup holds the same reference without relying on timing.
func TestCloseReleasesLockWithInheritedDescriptor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	first, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := syscall.Dup(int(first.file.Fd()))
	if err != nil {
		first.Close()
		t.Fatal(err)
	}
	defer syscall.Close(inherited)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	next, err := Lock(path)
	if err != nil {
		t.Fatalf("lock after owner closed it: %v", err)
	}
	defer next.Close()
	if _, err := Lock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("new owner has no exclusive lock: %v", err)
	}
}
