package queue

import (
	"encoding/binary"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestStagingStaysLockedUntilRename(t *testing.T) {
	s, _ := newClockStore(t, time.Now())
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	watchPublication(t, s, fd)
	addTaskJob(t, s, "job", "brief")
	var events [1024]byte
	n, err := syscall.Read(fd, events[:])
	if err != nil || n < syscall.SizeofInotifyEvent {
		t.Fatalf("read events: %d, %v", n, err)
	}
	if mask := binary.NativeEndian.Uint32(events[4:8]); mask&syscall.IN_MOVE_SELF == 0 {
		t.Fatalf("staging lock closed or removed before rename: %#x", mask)
	}
}

func watchPublication(t *testing.T, s *Store, fd int) {
	// Watch both events on one descriptor so the test cannot miss a short gap.
	s.Now = func() time.Time {
		folders, err := filepath.Glob(filepath.Join(s.folder, ".new-*"))
		if err != nil || len(folders) != 1 {
			t.Fatalf("staging folders %v, %v", folders, err)
		}
		if _, err := syscall.InotifyAddWatch(fd, folders[0], syscall.IN_MOVE_SELF); err != nil {
			t.Fatal(err)
		}
		if _, err := syscall.InotifyAddWatch(fd, filepath.Join(folders[0], ".busy"), syscall.IN_CLOSE_WRITE|syscall.IN_DELETE_SELF); err != nil {
			t.Fatal(err)
		}
		return time.Now()
	}
}
