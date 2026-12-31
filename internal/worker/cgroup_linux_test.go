package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAvailableGiB(t *testing.T) {
	root := t.TempDir()
	for path, value := range map[string]string{
		"user/slot/memory.max": "max", "user/memory.max": "4294967296", "user/memory.current": "1073741824",
		"memory/group/memory.limit_in_bytes": "2147483648", "memory/group/memory.usage_in_bytes": "1073741824",
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for membership, want := range map[string]int{"0::/user/slot\n": 3, "1:memory:/group": 1, "2:cpu:/group": 16, "": 16} {
		if n := availableGiB(16, membership, root); n != want {
			t.Errorf("%q got %d, want %d", membership, n, want)
		}
	}
}

func TestReclaimableCacheAndHybrid(t *testing.T) {
	for _, sub := range []string{"", "unified"} {
		root := t.TempDir()
		dir := filepath.Join(root, sub, "group")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string]string{"memory.max": "4294967296", "memory.current": "3221225472", "memory.stat": "inactive_file 2147483648\n"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if got := availableGiB(16, "0::/group", root); got != 3 {
			t.Errorf("%q got %d", sub, got)
		}
	}
}
