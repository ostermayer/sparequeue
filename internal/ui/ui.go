// Package ui draws the terminal UI of SpareQueue using only the standard library.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/watch"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const (
	pollEvery     = time.Second
	escWait       = 40 * time.Millisecond // distinguish lone Esc from a split escape sequence
	enterAlt      = "\x1b[?1049h\x1b[?25l"
	leaveAlt      = "\x1b[0m\x1b[?25h\x1b[?1049l"
	defaultWidth  = 80
	defaultHeight = 24
)

// Source gives the UI its snapshots and carries out user actions.
type Source interface {
	Snapshot(ctx context.Context) (watch.Snapshot, error)
	Mark(job, id string, verdict queue.Verdict) error
	MarkText(job string, verdict queue.Verdict) error
	StopWorker(ctx context.Context) error
}

// Local connects the UI to the hub or worker on this computer.
type Local struct {
	Watch *watch.Source
	Store *queue.Store // nil on a computer that is only a worker
	Paths config.Paths
}

func (l Local) Snapshot(ctx context.Context) (watch.Snapshot, error) {
	return l.Watch.Snapshot(ctx)
}

func (l Local) Mark(job, id string, verdict queue.Verdict) error {
	if l.Store == nil {
		return errors.New("marks are only available on the hub")
	}
	return l.Store.Mark(job, id, verdict, "")
}

// ErrStaleText means a newer text session finished after the UI last refreshed.
var ErrStaleText = errors.New("a newer text result arrived; refreshed — check it before marking")

// TextSessionMarker is an optional interface for grading a specific displayed text session.
type TextSessionMarker interface {
	MarkTextSession(job string, session int, verdict queue.Verdict) error
}

func (l Local) MarkText(job string, verdict queue.Verdict) error {
	if l.Store == nil {
		return errors.New("marks are only available on the hub")
	}
	return l.Store.MarkText(job, verdict, "")
}

func (l Local) MarkTextSession(job string, session int, verdict queue.Verdict) error {
	if l.Store == nil {
		return errors.New("marks are only available on the hub")
	}
	current, err := l.Store.Get(job)
	if err != nil {
		return err
	}
	latest := 0
	for _, s := range current.Sessions {
		if s.Text != "" {
			latest = s.Number
		}
	}
	if latest != 0 && latest != session {
		return ErrStaleText
	}
	return l.Store.MarkTextSession(job, session, verdict, "")
}

func (l Local) StopWorker(ctx context.Context) error {
	return worker.AskStop(ctx, l.Paths)
}

// terminal lets tests drive Run with a pipe or fake terminal while keeping one restore path.
type terminal struct {
	in      io.Reader
	out     io.Writer
	enter   func() (restore func(), err error)
	size    func() (width, height int)
	signals <-chan os.Signal
	resize  <-chan os.Signal
	color   bool
	now     func() time.Time
	tick    time.Duration
	quiet   time.Duration
}

// Run opens the terminal UI on standard input and output and blocks until the user quits or ctx ends.
func Run(ctx context.Context, source Source) error {
	inFD, outFD := int(os.Stdin.Fd()), int(os.Stdout.Fd())
	if !isTerminal(inFD) || !isTerminal(outFD) {
		return errors.New("sq ui needs a terminal")
	}
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigCh)

	winCh := make(chan os.Signal, 4)
	signal.Notify(winCh, syscall.SIGWINCH)
	defer signal.Stop(winCh)

	term := terminal{
		in:      os.Stdin,
		out:     os.Stdout,
		enter:   func() (func(), error) { return enterRaw(inFD) },
		size:    func() (int, int) { return termSize(outFD) },
		signals: sigCh,
		resize:  winCh,
		color:   useColor(os.LookupEnv),
		now:     time.Now,
		tick:    pollEvery,
	}
	return run(ctx, source, term)
}

func useColor(lookup func(string) (string, bool)) bool {
	if value, ok := lookup("NO_COLOR"); ok && value != "" {
		return false
	}
	if term, ok := lookup("TERM"); ok && (term == "" || term == "dumb") {
		return false
	}
	return true
}

// run manages raw mode, alternate screen, panic/signal restoration, and the event loop.
func run(ctx context.Context, source Source, term terminal) (err error) {
	restoreRaw, err := term.enter()
	if err != nil {
		return fmt.Errorf("enter raw mode: %w", err)
	}
	quiet := term.quiet
	if quiet <= 0 {
		quiet = defaultQuietWait
	}
	done := make(chan struct{})
	var closeDone sync.Once
	stopReader := func() { closeDone.Do(func() { close(done) }) }
	defer stopReader()

	reader := startInputReader(term.in, done, escWait)

	var once sync.Once
	restore := func() {
		once.Do(func() {
			// Drain paste until quiet, stop TTY reader so it releases the kernel read lock, then restore.
			reader.drain(quiet)
			stopReader()
			if reader.isTTY {
				<-reader.readDone
			}
			_, _ = io.WriteString(term.out, leaveAlt)
			restoreRaw()
		})
	}
	defer func() {
		restore()
		if recovered := recover(); recovered != nil {
			panic(recovered)
		}
	}()

	if _, err := io.WriteString(term.out, enterAlt); err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if term.signals != nil {
		go func() {
			select {
			case <-term.signals:
				cancel()
			case <-done:
			}
		}()
	}

	state := State{Color: term.color, Now: term.now()}
	refresh := func() {
		state.Now = term.now()
		snap, snapErr := source.Snapshot(runCtx)
		if snapErr != nil {
			if runCtx.Err() != nil {
				return
			}
			state.Err = snapErr.Error()
			return
		}
		state.Err = ""
		state.Apply(snap)
		state.refreshExtras(runCtx, source)
	}
	draw := func() error {
		w, h := term.size()
		if w <= 0 {
			w = defaultWidth
		}
		if h <= 0 {
			h = defaultHeight
		}
		state.Width, state.Height = w, h
		state.Now = term.now()
		lines := Render(state, w, h)
		_, writeErr := io.WriteString(term.out, frame(lines))
		return writeErr
	}

	refresh()
	if err := draw(); err != nil {
		return err
	}

	interval := term.tick
	if interval <= 0 {
		interval = pollEvery
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-term.resize:
			if err := draw(); err != nil {
				return err
			}
		case <-ticker.C:
			refresh()
			if runCtx.Err() != nil {
				return nil
			}
			if err := draw(); err != nil {
				return err
			}
		case ev, ok := <-reader.events:
			if !ok {
				return nil
			}
			quit, needRefresh := state.dispatchEvent(runCtx, ev, source, reader, quiet)
			if quit || runCtx.Err() != nil {
				return nil
			}
			if needRefresh {
				refresh()
			}
			if err := draw(); err != nil {
				return err
			}
		case rerr := <-reader.errs:
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}
