package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/text"
)

type progressPrinter struct {
	out       io.Writer
	isTTY     bool
	width     int
	lastLine  string
	lastPhase string
	lastStep  int
	inLine    bool
	lastWidth int
}

func newProgressPrinter(out io.Writer) *progressPrinter {
	f, ok := raw(out).(*os.File)
	ttyOut := ok && isTerminal(f)
	w := 80
	if ttyOut {
		w = outTermWidth(f)
	}
	return &progressPrinter{out: out, isTTY: ttyOut, width: w, lastStep: -1}
}

func outTermWidth(f *os.File) int {
	var ws struct{ row, col, xpixel, ypixel uint16 }
	if _, _, err := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); err == 0 && ws.col > 0 {
		return int(ws.col)
	}
	if cols, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && cols > 0 {
		return cols
	}
	return 80
}

func (pp *progressPrinter) update(p setup.Progress) {
	if pp.isTTY {
		fit := text.Line(setup.FormatProgressWidth(p, max(pp.width-1, 1)))
		if pp.inLine && pp.lastPhase != "" && pp.lastPhase != p.Phase {
			fmt.Fprintln(pp.out)
			pp.inLine = false
			pp.lastWidth = 0
		}
		if fit == pp.lastLine && pp.inLine {
			return
		}
		pp.lastWidth = writeStatusLine(pp.out, fit, pp.lastWidth)
		pp.lastLine = fit
		pp.lastPhase = p.Phase
		pp.inLine = true
		return
	}
	line := text.Line(setup.FormatProgress(p))
	// Non-terminal: print on phase change, new testing phase detail, or every 10% step.
	if p.Phase == "testing" {
		if line != pp.lastLine {
			pp.lastPhase = p.Phase
			pp.lastLine = line
			fmt.Fprintln(pp.out, line)
		}
		return
	}
	if p.Phase != pp.lastPhase {
		pp.lastPhase = p.Phase
		pp.lastStep = -1
		if p.Total <= 0 {
			pp.lastLine = line
			fmt.Fprintln(pp.out, line)
			return
		}
	}
	if p.Total > 0 {
		pct := min(int(p.Done*100/p.Total), 100)
		step := pct / 10
		if step > pp.lastStep {
			pp.lastStep = step
			pp.lastLine = line
			fmt.Fprintln(pp.out, line)
		}
	}
}

func (pp *progressPrinter) finish() {
	if pp.inLine {
		fmt.Fprintln(pp.out)
		pp.inLine = false
		pp.lastWidth = 0
	}
}
