package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/text"
)

func tty(f *os.File, op uintptr, term *syscall.Termios) error {
	for {
		_, _, err := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), op, uintptr(unsafe.Pointer(term)))
		if err == 0 {
			return nil
		}
		if err != syscall.EINTR {
			return err
		}
	}
}
func isTerminal(f *os.File) bool { return tty(f, getTTY, new(syscall.Termios)) == nil }
func interactive(out io.Writer) bool {
	f, ok := raw(out).(*os.File)
	return ok && isTerminal(f) && isTerminal(os.Stdin)
}

type questions struct {
	file  *os.File
	in    *bufio.Reader
	out   io.Writer
	extra bool // input arrived that belongs to no question
}

func dialog(in io.Reader, out io.Writer) *questions {
	f, _ := in.(*os.File)
	if f != nil && !isTerminal(f) {
		f = nil
	}
	return &questions{file: f, in: bufio.NewReaderSize(in, 2048), out: out}
}

// ignored reports once that input was dropped. The question then needs a typed answer.
func (q *questions) ignored(ctx context.Context) (bool, error) {
	if err := q.settle(ctx); err != nil || !q.extra {
		return false, err
	}
	q.extra = false
	_, err := fmt.Fprintln(q.out, "Extra text was ignored.")
	return true, err
}

func (q *questions) line(ctx context.Context, prompt string) (string, error) {
	for {
		if _, err := q.ignored(ctx); err != nil {
			return "", err
		}
		s, err := q.read(ctx, prompt)
		if err != nil {
			return "", err
		}
		if q.extra {
			q.extra = false
			fmt.Fprintln(q.out, "Extra text was ignored.")
			continue
		}
		return s, nil
	}
}

func (q *questions) read(ctx context.Context, prompt string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := fmt.Fprint(q.out, prompt+" "); err != nil {
		return "", err
	}
	if q.file != nil {
		for {
			if ctx.Err() != nil {
				_ = q.settle(context.Background())
				return "", ctx.Err()
			}
			ready, err := fdReady(int(q.file.Fd()), 25*time.Millisecond)
			if err == syscall.EINTR {
				continue
			}
			if err != nil {
				return "", err
			}
			if ready {
				break
			}
		}
		line, err := q.in.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			err = errors.New("input too long")
		}
		serr := q.settle(context.Background())
		if errors.Is(serr, context.Canceled) {
			return "", context.Canceled
		}
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(line)), nil
	}
	type answer struct {
		s   string
		err error
	}
	done := make(chan answer, 1)
	go func() {
		line, err := q.in.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			err = errors.New("input too long")
		}
		done <- answer{strings.TrimSpace(string(line)), err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case a := <-done:
		return a.s, a.err
	}
}
func (q *questions) confirm(ctx context.Context, prompt string, yes bool) (bool, error) {
	for {
		dropped, err := q.ignored(ctx)
		if err != nil {
			return false, err
		}
		yes = yes && !dropped
		suffix := " [y/N]"
		if yes {
			suffix = " [Y/n]"
		}
		s, err := q.read(ctx, prompt+suffix)
		if err != nil {
			return false, err
		}
		if q.extra {
			q.extra = false
			yes = false
			fmt.Fprintln(q.out, "Extra text was ignored.")
			continue
		}
		switch strings.ToLower(s) {
		case "":
			return yes, nil
		case "yes", "y":
			return true, nil
		case "no", "n":
			return false, nil
		}
		fmt.Fprintln(q.out, "Type y or n.")
	}
}
func (q *questions) selectOne(ctx context.Context, label string, choices []string, def int) (int, error) {
	for i, v := range choices {
		fmt.Fprintf(q.out, "%d  %s\n", i+1, text.Line(v))
	}
	for {
		dropped, err := q.ignored(ctx)
		if err != nil {
			return -1, err
		}
		if dropped {
			def = -1
		}
		prompt := label
		if def >= 0 {
			prompt += fmt.Sprintf(" [%d]", def+1)
		}
		s, err := q.read(ctx, prompt)
		if err != nil {
			return -1, err
		}
		if q.extra {
			q.extra = false
			def = -1
			fmt.Fprintln(q.out, "Extra text was ignored.")
			continue
		}
		if s == "" && def >= 0 {
			return def, nil
		}
		n, err := strconv.Atoi(s)
		if err == nil && n >= 1 && n <= len(choices) {
			return n - 1, nil
		}
		fmt.Fprintf(q.out, "Choose a number from 1 to %d.\n", len(choices))
	}
}
func home(ctx context.Context, out io.Writer) error {
	p, err := config.DefaultPaths()
	if err != nil {
		return err
	}
	cfg, err := loadOptionalConfig(p.Config)
	if err != nil {
		return err
	}
	if cfg == nil {
		store, err := pool.Open(p.State)
		if err != nil {
			return err
		}
		if _, err = store.LoadJoined(); errors.Is(err, pool.ErrNotJoined) {
			n, err := dialog(os.Stdin, out).selectOne(ctx, "Choice", []string{"Make this computer the hub", "Join a hub"}, 0)
			if err != nil {
				return err
			}
			return (command{action: []string{"invite", "join"}[n]}).execute(ctx, out)
		} else if err != nil {
			return err
		}
	}
	return (command{action: "ui"}).execute(ctx, out)
}
