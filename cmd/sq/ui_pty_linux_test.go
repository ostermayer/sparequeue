//go:build linux

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func getTermios(t *testing.T, f *os.File) syscall.Termios {
	t.Helper()
	var term syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TCGETS, uintptr(unsafe.Pointer(&term))); errno != 0 {
		t.Fatalf("TCGETS: %v", errno)
	}
	return term
}

func TestSqUIPtyEarlyFailPasteAndCtrlCRestore(t *testing.T) {
	i := install(t)

	// Case 1: sq ui fails early (corrupt config.json) with pasted text:
	// guardTerminal drains and flushes input before exiting so nothing reaches the shell.
	home1 := i.home("ui-early")
	if err := os.MkdirAll(home1, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home1, "config.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	cEarly := i.console("ui")
	beforeEarly := getTermios(t, cEarly.master)
	cEarly.send("\x1aid\n")
	cEarly.exit(1)
	cEarly.empty()
	afterEarly := getTermios(t, cEarly.master)
	if afterEarly.Cc[syscall.VSUSP] != beforeEarly.Cc[syscall.VSUSP] || afterEarly.Cc[syscall.VQUIT] != beforeEarly.Cc[syscall.VQUIT] {
		t.Fatalf("stop keys not restored after early fail: before=%v after=%v", beforeEarly.Cc, afterEarly.Cc)
	}

	// Case 2: sq ui runs on a valid home, ignores Ctrl-Z / Ctrl-\, exits on Ctrl-C with trailing paste,
	// drops trailing paste, and restores terminal attributes (ICANON, ECHO, ISIG, VSUSP, VQUIT).
	i.home("ui-ok")
	c := i.console("ui")
	before := getTermios(t, c.master)
	c.until("SpareQueue")
	time.Sleep(50 * time.Millisecond)
	c.send("\x1a\x1c")
	time.Sleep(50 * time.Millisecond)
	c.send("\x03id\n")
	c.exit(0)
	c.empty()
	after := getTermios(t, c.master)
	if after.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) != before.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) {
		t.Fatalf("terminal Lflag not restored after Ctrl-C: before=%#x after=%#x", before.Lflag, after.Lflag)
	}
	if after.Cc[syscall.VSUSP] == noKey || after.Cc[syscall.VQUIT] == noKey {
		t.Fatalf("stop keys not restored after Ctrl-C: VSUSP=%d VQUIT=%d", after.Cc[syscall.VSUSP], after.Cc[syscall.VQUIT])
	}

	// Case 3: sq ui exits cleanly on 'q' and restores terminal attributes.
	c2 := i.console("ui")
	before2 := getTermios(t, c2.master)
	c2.until("SpareQueue")
	time.Sleep(50 * time.Millisecond)
	c2.send("q")
	c2.exit(0)
	c2.empty()
	after2 := getTermios(t, c2.master)
	if after2.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) != before2.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) {
		t.Fatalf("terminal Lflag not restored after q: before=%#x after=%#x", before2.Lflag, after2.Lflag)
	}
}
