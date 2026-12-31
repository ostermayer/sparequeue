//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
)

func openProgressPTY(t *testing.T, cols, rows uint16) (master, slave *os.File) {
	t.Helper()
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("open /dev/ptmx: %v", err)
	}
	var unlock int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		_ = m.Close()
		t.Fatalf("TIOCSPTLCK: %v", errno)
	}
	var ptn uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, m.Fd(), syscall.TIOCGPTN, uintptr(unsafe.Pointer(&ptn))); errno != 0 {
		_ = m.Close()
		t.Fatalf("TIOCGPTN: %v", errno)
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", ptn), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		_ = m.Close()
		t.Fatalf("open slave pty: %v", err)
	}
	ws := struct{ row, col, xpixel, ypixel uint16 }{row: rows, col: cols}
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, s.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	return m, s
}

func TestProgressPrinterRealPTYThroughTerminalWriter(t *testing.T) {
	master, slave := openProgressPTY(t, 80, 24)
	defer master.Close()

	// Use the exact &terminal{to: slave} writer that main.go uses.
	termOut := &terminal{to: slave}
	pp := newProgressPrinter(termOut)
	if !pp.isTTY || pp.width != 80 {
		_ = slave.Close()
		t.Fatalf("expected TTY width 80, got isTTY=%v width=%d", pp.isTTY, pp.width)
	}

	gotCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(master)
		gotCh <- string(b)
	}()

	// Long filename + hostile ANSI/CR sequences from untrusted publisher.
	pp.update(setup.Progress{
		Active: true, Phase: "model",
		Detail: "qwen2.5-coder-1.5b-instruct-q4_k_m\x1b[31m\r\x1b]0;evil\x07.gguf",
		Done:   1000 << 20, Total: 1100 << 20, Speed: 60 << 20,
	})
	pp.update(setup.Progress{
		Active: true, Phase: "model",
		Detail: "qwen2.5-coder-1.5b-instruct-q4_k_m.gguf",
		Done:   1100 << 20, Total: 1100 << 20, Speed: 60 << 20,
	})
	pp.update(setup.Progress{Active: true, Phase: "testing", Detail: "Testing sandbox"})
	pp.update(setup.Progress{Active: true, Phase: "testing", Detail: "Loading model"})
	pp.finish()
	_ = slave.Close()

	rawOut := <-gotCh
	if strings.Contains(rawOut, "\x1b") || strings.Contains(rawOut, "\x07") {
		t.Fatalf("escape sequence leaked to PTY: %q", rawOut)
	}
	if !strings.Contains(rawOut, "\r") {
		t.Fatalf("expected real carriage return on PTY for single-line updates: %q", rawOut)
	}
	if !strings.Contains(rawOut, "left") {
		t.Fatalf("expected 'left' to stay unclipped at 80 cols: %q", rawOut)
	}
	if !strings.Contains(rawOut, "Testing sandbox...") || !strings.Contains(rawOut, "Loading model...") {
		t.Fatalf("expected real sandbox testing phases in output: %q", rawOut)
	}
	for _, seg := range strings.Split(strings.ReplaceAll(rawOut, "\n", "\r"), "\r") {
		if text.Width(seg) > 79 {
			t.Fatalf("segment wider than 79 cols (%d): %q", text.Width(seg), seg)
		}
	}
}
