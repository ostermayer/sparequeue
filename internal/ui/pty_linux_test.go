//go:build linux

package ui

import (
	"context"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/session"
	"github.com/ostermayer/sparequeue/internal/watch"
)

func openPTY(t *testing.T) (master, slave *os.File) {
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
	ws := winsize{Row: 24, Col: 80}
	_, _, _ = syscall.Syscall(syscall.SYS_IOCTL, s.Fd(), syscall.TIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	return m, s
}

func getTermios(t *testing.T, fd uintptr) syscall.Termios {
	t.Helper()
	var term syscall.Termios
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TCGETS, uintptr(unsafe.Pointer(&term))); errno != 0 {
		t.Fatalf("TCGETS: %v", errno)
	}
	return term
}

func TestPTYRawModeAndSize(t *testing.T) {
	master, slave := openPTY(t)
	defer master.Close()
	defer slave.Close()

	fd := int(slave.Fd())
	if !isTerminal(fd) {
		t.Fatal("expected slave PTY to be detected as terminal")
	}
	if w, h := termSize(fd); w != 80 || h != 24 {
		t.Fatalf("got size %dx%d, want 80x24", w, h)
	}

	before := getTermios(t, slave.Fd())
	restore, err := enterRaw(fd)
	if err != nil {
		t.Fatalf("enterRaw: %v", err)
	}
	during := getTermios(t, slave.Fd())
	if during.Lflag&(syscall.ECHO|syscall.ICANON|syscall.ISIG) != 0 {
		t.Fatalf("raw mode did not clear ECHO/ICANON/ISIG: %#x", during.Lflag)
	}
	restore()
	after := getTermios(t, slave.Fd())
	if after != before {
		t.Fatalf("termios not restored: before=%+v after=%+v", before, after)
	}
}

// TestUIDemo runs the interactive UI against demo data when SPAREQUEUE_UI_DEMO is set.
func TestUIDemo(t *testing.T) {
	mode := os.Getenv("SPAREQUEUE_UI_DEMO")
	if mode == "" {
		return
	}
	now := time.Now()
	src := newDemoSource(now, mode == "worker")
	if err := Run(context.Background(), src); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

type demoSource struct {
	mu   sync.Mutex
	snap watch.Snapshot
}

func newDemoSource(now time.Time, asWorker bool) *demoSource {
	if asWorker {
		return &demoSource{snap: watch.Snapshot{
			Role: watch.Worker, Running: true,
			Machines: []watch.Machine{{Name: "worker-1", Model: "model-alpha", State: llm.Ready}},
		}}
	}
	jobs := []queue.Job{
		{
			Name: "auth-audit", Kind: "review", Revision: "a1b2c3d4e5f6", Phase: queue.Waiting,
			Sessions: []queue.Session{{
				Number: 1, Model: "model-alpha",
				Findings: []queue.Finding{
					{
						ID: "1.1", Verdict: queue.Unchecked,
						Finding: session.Finding{
							Number: 1, Severity: session.High, Title: "Missing origin check on local handler",
							File: "internal/auth/check.go", Line: 42,
							Details:    "Any local page can call the endpoint without a token check.",
							Evidence:   "Handler reads the body before validating the origin header.",
							Suggestion: "Reject requests whose Origin header does not match.",
						},
					},
					{
						ID: "1.2", Verdict: queue.Wrong,
						Finding: session.Finding{
							Number: 2, Severity: session.Low, Title: "Redundant nil guard",
							File: "internal/auth/check.go", Line: 88,
							Details: "Slice range already handles nil safely.",
						},
					},
				},
				Checked: []session.Place{{File: "internal/auth/check.go", Notes: "verified token flow"}},
			}},
		},
		{
			Name: "docs-summary", Kind: "task", Phase: queue.Done,
			Sessions: []queue.Session{{
				Number: 1, Model: "model-beta", Ended: true, Verdict: queue.Unchecked,
				Text: "All five commands match docs/cli.md.\n\nNo missing flags or stale paths found.",
			}},
		},
		{Name: "queue-fuzz", Kind: "review", Phase: queue.Failed, Reason: "step limit reached"},
	}
	return &demoSource{snap: watch.Snapshot{
		Role: watch.Hub, Running: true,
		Machines: []watch.Machine{
			{Name: "worker-1", Model: "model-alpha", State: llm.Working, Jobs: []watch.Running{
				{Name: "auth-audit", Since: now.Add(-12*time.Minute - 5*time.Second), Steps: 6, Tokens: 4200, Speed: 44},
			}},
			{Name: "worker-2", Model: "model-beta", State: llm.Ready},
			{Name: "worker-3", Model: "model-beta", State: llm.Asleep},
			{Name: "worker-4", Model: "", State: llm.Gone},
		},
		Jobs:   jobs,
		Models: queue.CountByModel(jobs),
	}}
}

func (d *demoSource) Snapshot(context.Context) (watch.Snapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snap, nil
}

func (d *demoSource) Mark(jobName, id string, verdict queue.Verdict) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.snap.Jobs {
		if d.snap.Jobs[i].Name != jobName {
			continue
		}
		for j := range d.snap.Jobs[i].Sessions {
			for k := range d.snap.Jobs[i].Sessions[j].Findings {
				if d.snap.Jobs[i].Sessions[j].Findings[k].ID == id {
					d.snap.Jobs[i].Sessions[j].Findings[k].Verdict = verdict
				}
			}
		}
	}
	d.snap.Models = queue.CountByModel(d.snap.Jobs)
	return nil
}

func (d *demoSource) MarkText(jobName string, verdict queue.Verdict) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.snap.Jobs {
		if d.snap.Jobs[i].Name != jobName {
			continue
		}
		for j := len(d.snap.Jobs[i].Sessions) - 1; j >= 0; j-- {
			if d.snap.Jobs[i].Sessions[j].Text != "" {
				d.snap.Jobs[i].Sessions[j].Verdict = verdict
				break
			}
		}
	}
	d.snap.Models = queue.CountByModel(d.snap.Jobs)
	return nil
}

func (d *demoSource) StopWorker(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap.Running = false
	if len(d.snap.Machines) > 0 {
		d.snap.Machines[0].State = llm.Gone
	}
	return nil
}
