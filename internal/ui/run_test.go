package ui

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/watch"
)

type fakeSource struct {
	mu        sync.Mutex
	snap      watch.Snapshot
	snapErr   error
	onSnap    func(context.Context)
	marks     []string
	textMarks []string
	markErr   error
	stopped   int
	stopErr   error
}

func (f *fakeSource) Snapshot(ctx context.Context) (watch.Snapshot, error) {
	f.mu.Lock()
	cb := f.onSnap
	snap, err := f.snap, f.snapErr
	f.mu.Unlock()
	if cb != nil {
		cb(ctx)
	}
	return snap, err
}

func (f *fakeSource) Mark(job, id string, verdict queue.Verdict) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil {
		return f.markErr
	}
	f.marks = append(f.marks, job+":"+id+"="+string(verdict))
	return nil
}

func (f *fakeSource) MarkText(job string, verdict queue.Verdict) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil {
		return f.markErr
	}
	f.textMarks = append(f.textMarks, job+"="+string(verdict))
	return nil
}

func (f *fakeSource) StopWorker(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopErr != nil {
		return f.stopErr
	}
	f.stopped++
	f.snap.Running = false
	return nil
}

func TestHandleActionsAndConfirmStop(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	src := &fakeSource{snap: demoHubState(now, false).Snapshot}
	st := demoHubState(now, false)

	// Open first job (findings) and mark real then wrong.
	st.Handle(t.Context(), KeyEnter, src)
	if st.View != ViewJob || st.OpenedJob != "auth-audit" {
		t.Fatalf("expected ViewJob auth-audit, got %v %q", st.View, st.OpenedJob)
	}
	st.Handle(t.Context(), KeyReal, src)
	st.Handle(t.Context(), KeyWrong, src)
	if got := strings.Join(src.marks, ","); got != "auth-audit:1.1=real,auth-audit:1.1=wrong" {
		t.Fatalf("unexpected finding marks: %s", got)
	}

	// Open help and return to ViewJob via Esc.
	st.Handle(t.Context(), KeyHelp, src)
	if st.View != ViewHelp {
		t.Fatalf("expected ViewHelp")
	}
	st.Handle(t.Context(), KeyEsc, src)
	if st.View != ViewJob {
		t.Fatalf("expected return to ViewJob, got %v", st.View)
	}

	// Back to main, move to text job, open and mark good/bad.
	st.Handle(t.Context(), KeyEsc, src)
	st.Handle(t.Context(), KeyDown, src)
	st.Handle(t.Context(), KeyEnter, src)
	st.Handle(t.Context(), KeyGood, src)
	st.Handle(t.Context(), KeyBad, src)
	if got := strings.Join(src.textMarks, ","); got != "docs-summary=good,docs-summary=bad" {
		t.Fatalf("unexpected text marks: %s", got)
	}

	// Worker stop asks first: n cancels, y stops.
	wsrc := &fakeSource{snap: watch.Snapshot{
		Role: watch.Worker, Running: true,
		Machines: []watch.Machine{{Name: "worker-1", Model: "model-a", State: llm.Ready}},
	}}
	wst := State{Snapshot: wsrc.snap}
	wst.Handle(t.Context(), KeyStop, wsrc)
	if !wst.ConfirmStop || wsrc.stopped != 0 {
		t.Fatalf("expected stop confirmation before stopping")
	}
	wst.Handle(t.Context(), KeyNo, wsrc)
	if wst.ConfirmStop || wsrc.stopped != 0 {
		t.Fatalf("expected cancel to leave worker running")
	}
	wst.Handle(t.Context(), KeyStop, wsrc)
	wst.Handle(t.Context(), KeyYes, wsrc)
	if wsrc.stopped != 1 {
		t.Fatalf("expected worker stopped once, got %d", wsrc.stopped)
	}
}

func TestRunResizeAndQuit(t *testing.T) {
	now := time.Date(2026, 12, 29, 18, 0, 0, 0, time.UTC)
	src := &fakeSource{snap: demoHubState(now, false).Snapshot}
	pr, pw := io.Pipe()
	defer pw.Close()

	var out bytes.Buffer
	var outMu sync.Mutex
	safeOut := &syncWriter{mu: &outMu, w: &out}

	var width, height atomic.Int32
	width.Store(80)
	height.Store(24)
	var restored atomic.Int32
	resizeCh := make(chan os.Signal, 2)

	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), src, terminal{
			in:     pr,
			out:    safeOut,
			enter:  func() (func(), error) { return func() { restored.Add(1) }, nil },
			size:   func() (int, int) { return int(width.Load()), int(height.Load()) },
			resize: resizeCh,
			color:  false,
			now:    func() time.Time { return now },
			tick:   time.Hour,
		})
	}()

	waitOut := func(sub string) {
		t.Helper()
		for range 400 {
			outMu.Lock()
			ok := strings.Contains(out.String(), sub)
			outMu.Unlock()
			if ok {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %q", sub)
	}
	waitOut("SpareQueue  hub")
	width.Store(40)
	height.Store(16)
	resizeCh <- syscall.SIGWINCH
	waitOut("SpareQueue hub")
	_, _ = pw.Write([]byte("q"))

	if err := <-done; err != nil {
		t.Fatalf("run returned error: %v", err)
	}
	if restored.Load() != 1 {
		t.Fatalf("expected raw mode restored once, got %d", restored.Load())
	}
	outMu.Lock()
	rendered := out.String()
	outMu.Unlock()
	if !strings.HasPrefix(rendered, enterAlt) || !strings.HasSuffix(rendered, leaveAlt) {
		t.Fatalf("expected enterAlt and leaveAlt around output")
	}
	if !strings.Contains(rendered, "SpareQueue hub") {
		t.Fatalf("expected 40-column compact header after resize")
	}
}

func TestRunRestoresTerminalAfterPanic(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	var out bytes.Buffer
	var restored atomic.Int32
	src := &fakeSource{onSnap: func(context.Context) { panic("boom") }}

	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = run(t.Context(), src, terminal{
			in:    pr,
			out:   &out,
			enter: func() (func(), error) { return func() { restored.Add(1) }, nil },
			size:  func() (int, int) { return 80, 24 },
			now:   time.Now,
			tick:  time.Hour,
		})
	}()

	if recovered != "boom" {
		t.Fatalf("expected panic to propagate, got %v", recovered)
	}
	if restored.Load() != 1 {
		t.Fatalf("terminal raw mode not restored after panic")
	}
	if !strings.HasSuffix(out.String(), leaveAlt) {
		t.Fatalf("terminal alternate screen not restored after panic")
	}
}

func TestRunRestoresTerminalAfterSignal(t *testing.T) {
	pr, pw := io.Pipe()
	defer pw.Close()

	var out bytes.Buffer
	var outMu sync.Mutex
	var restored atomic.Int32
	sigCh := make(chan os.Signal, 1)
	started := make(chan struct{})

	// Block Snapshot on ctx to prove a signal unblocks it and restores the terminal.
	src := &fakeSource{onSnap: func(ctx context.Context) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-ctx.Done()
	}}

	done := make(chan error, 1)
	go func() {
		done <- run(t.Context(), src, terminal{
			in:      pr,
			out:     &syncWriter{mu: &outMu, w: &out},
			enter:   func() (func(), error) { return func() { restored.Add(1) }, nil },
			size:    func() (int, int) { return 80, 24 },
			signals: sigCh,
			now:     time.Now,
			tick:    time.Hour,
		})
	}()

	<-started
	sigCh <- syscall.SIGTERM

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("unexpected error after signal: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for run to exit on SIGTERM")
	}
	if restored.Load() != 1 {
		t.Fatalf("terminal raw mode not restored after signal")
	}
	outMu.Lock()
	defer outMu.Unlock()
	if !strings.HasSuffix(out.String(), leaveAlt) {
		t.Fatalf("alternate screen not restored after signal")
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
