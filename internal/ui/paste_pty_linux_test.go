//go:build linux

package ui

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func runUIOnPTY(t *testing.T, src Source, master, slave *os.File) (done <-chan error, out *bytes.Buffer, mu *sync.Mutex) {
	t.Helper()
	var buf bytes.Buffer
	var m sync.Mutex
	ch := make(chan error, 1)
	fd := int(slave.Fd())
	go func() {
		ch <- run(t.Context(), src, terminal{
			in:    slave,
			out:   &syncWriter{mu: &m, w: &buf},
			enter: func() (func(), error) { return enterRaw(fd) },
			size:  func() (int, int) { return termSize(fd) },
			now:   time.Now,
			tick:  time.Hour,
			quiet: 300 * time.Millisecond,
		})
	}()
	return ch, &buf, &m
}

// TestPTYDrainLongPasteAndTextFields exercises paste draining on a real Linux PTY:
// (1) long paste starting with Ctrl-C leaves zero unread bytes on the PTY after UI exits;
// (2) Esc followed by "q\nCMD\n" drains completely so UI does NOT quit and zero bytes leak;
// (3) pasted invite + "\ny\nq\n" drops trailing keys, does NOT act on Enter, and never connects.
func TestPTYDrainLongPasteAndTextFields(t *testing.T) {
	sec, _, _ := pool.NewSecret()
	tok, err := pool.EncodeInvite(pool.Invite{Address: "10.0.0.5:7429", Fingerprint: strings.Repeat("a", 64), Secret: sec})
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: Ctrl-C + 9000 bytes + "\ntouch RAN\n" written from a writer goroutine.
	t.Run("long-ctrl-c", func(t *testing.T) {
		master, slave := openPTY(t)
		defer master.Close()
		defer slave.Close()
		ctrl := &fakeController{fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker}}}
		done, buf, mu := runUIOnPTY(t, ctrl, master, slave)
		waitBufContains(t, buf, mu, "SpareQueue", 3*time.Second)
		payload := append([]byte("i"), append([]byte{3}, append(bytes.Repeat([]byte("A"), 9000), []byte("\ntouch RAN\n")...)...)...)
		writeDone := make(chan struct{})
		go func() {
			defer close(writeDone)
			_, _ = master.Write(payload)
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("UI hung on long Ctrl-C paste")
		}
		<-writeDone
		// Verify zero bytes remain readable from the slave PTY (nothing leaked to a parent shell).
		assertPTYEmpty(t, slave)
	})

	// Case 2: Esc + 5000 spaces + "q\nCMD\n" inside ViewJoin: UI returns to ViewMain, does NOT quit, nothing leaks.
	t.Run("esc-then-q", func(t *testing.T) {
		master, slave := openPTY(t)
		defer master.Close()
		defer slave.Close()
		ctrl := &fakeController{fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker}}}
		done, buf, mu := runUIOnPTY(t, ctrl, master, slave)
		waitBufContains(t, buf, mu, "SpareQueue", 3*time.Second)
		_, _ = master.Write([]byte("i"))
		waitBufContains(t, buf, mu, "Join Pool", 3*time.Second)
		payload := append([]byte{0x1b}, append(bytes.Repeat([]byte(" "), 5000), []byte("q\ntouch RAN\n")...)...)
		go func() { _, _ = master.Write(payload) }()
		waitBufContains(t, buf, mu, "Extra text was ignored.", 5*time.Second)
		select {
		case <-done:
			t.Fatal("UI quit on trailing q after Esc paste")
		default:
		}
		_, _ = master.Write([]byte("q"))
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("UI did not quit on clean q")
		}
		assertPTYEmpty(t, slave)
	})

	// Case 3: invite + "\nyq\n" drops trailing keys, does NOT act on Enter, does NOT join or quit.
	t.Run("invite-plus-yq", func(t *testing.T) {
		master, slave := openPTY(t)
		defer master.Close()
		defer slave.Close()
		ctrl := &fakeController{fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker}}}
		done, buf, mu := runUIOnPTY(t, ctrl, master, slave)
		waitBufContains(t, buf, mu, "SpareQueue", 3*time.Second)
		_, _ = master.Write([]byte("i"))
		waitBufContains(t, buf, mu, "Join Pool", 3*time.Second)
		_, _ = master.Write([]byte(tok + "\nyq\n"))
		waitBufContains(t, buf, mu, "Extra text was ignored.", 5*time.Second)
		select {
		case <-done:
			t.Fatal("UI quit on trailing q in invite paste")
		default:
		}
		if ctrl.joinedToken != "" {
			t.Fatalf("pasted invite + y connected: %q", ctrl.joinedToken)
		}
		_, _ = master.Write([]byte{3}) // clean Ctrl-C to exit
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("UI did not exit on Ctrl-C")
		}
		assertPTYEmpty(t, slave)
	})

	// Case 4: paste on a real PTY while power question is open must not answer it.
	t.Run("power-question-paste", func(t *testing.T) {
		master, slave := openPTY(t)
		defer master.Close()
		defer slave.Close()
		ctrl := &fakeController{
			fakeSource: fakeSource{snap: watch.Snapshot{Role: watch.Worker, Running: true}},
			details: WorkerDetails{Power: PowerState{
				Question: &PowerQuestion{ID: "q-pty", Prompt: "On battery. Work anyway?", Deadline: time.Now().Add(time.Minute)},
			}},
		}
		done, buf, mu := runUIOnPTY(t, ctrl, master, slave)
		waitBufContains(t, buf, mu, "Work anyway?", 3*time.Second)
		_, _ = master.Write([]byte("d/path/paste\n"))
		waitBufContains(t, buf, mu, "Extra text was ignored.", 3*time.Second)
		if len(ctrl.answers) != 0 {
			t.Fatalf("PTY paste answered power question: %v", ctrl.answers)
		}
		_, _ = master.Write([]byte{3})
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("UI did not exit on Ctrl-C")
		}
		assertPTYEmpty(t, slave)
	})
}

func waitBufContains(t *testing.T, buf *bytes.Buffer, mu *sync.Mutex, sub string, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		mu.Lock()
		ok := strings.Contains(buf.String(), sub)
		mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	got := buf.String()
	mu.Unlock()
	t.Fatalf("timed out waiting for %q in output (%d bytes)", sub, len(got))
}

func assertPTYEmpty(t *testing.T, slave *os.File) {
	t.Helper()
	type pollfd struct {
		fd      int32
		events  int16
		revents int16
	}
	pfd := pollfd{fd: int32(slave.Fd()), events: 1}
	ts := syscall.NsecToTimespec((200 * time.Millisecond).Nanoseconds())
	n, _, errno := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&pfd)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if errno != 0 && errno != syscall.EINTR {
		t.Fatalf("ppoll: %v", errno)
	}
	if n > 0 {
		buf := make([]byte, 256)
		got, _ := syscall.Read(int(slave.Fd()), buf)
		t.Fatalf("PTY still had %d unread bytes after UI exit: %q", got, string(buf[:max(got, 0)]))
	}
}
