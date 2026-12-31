package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"syscall"
)

// Whoever writes an invite message controls the pasted text. This file takes the whole paste
// out of the terminal. Nothing of it answers a question or reaches the shell after sq ends.

const (
	quietTenths = 3 // of a second without input: the paste is over
	maxPaste    = 4096

	ctrlC, ctrlD, ctrlU = 0x03, 0x04, 0x15
	backspace, del      = 0x08, 0x7f
)

// paste runs read while every key is plain input: no echo, no signals, no flow control.
func (q *questions) paste(read func() error) (err error) {
	var old syscall.Termios
	if err = tty(q.file, getTTY, &old); err != nil {
		return err
	}
	plain := old
	plain.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.ECHONL | syscall.ISIG | syscall.IEXTEN
	plain.Iflag &^= syscall.IXON
	plain.Cc[syscall.VMIN], plain.Cc[syscall.VTIME] = 0, quietTenths
	if err = tty(q.file, setTTY, &plain); err != nil {
		return err
	}
	defer func() {
		if tty(q.file, flushTTY, &old) != nil {
			err = errors.New("restore terminal echo with stty echo")
		}
	}()
	return read()
}

// chunk returns no bytes when the terminal is quiet.
func (q *questions) chunk(buffer []byte) (int, error) {
	for {
		n, err := syscall.Read(int(q.file.Fd()), buffer)
		if err != syscall.EINTR {
			return max(n, 0), err
		}
	}
}

// drain drops input until the terminal is quiet. Ctrl-C still cancels, but only after the rest is gone.
func (q *questions) drain(ctx context.Context) error {
	var stopped error
	buffer := make([]byte, maxPaste)
	for {
		n, err := q.chunk(buffer)
		if err != nil {
			return err
		}
		if n == 0 || ctx.Err() != nil {
			return errors.Join(stopped, ctx.Err())
		}
		q.extra = true
		for _, key := range buffer[:n] {
			if key == ctrlC {
				stopped = context.Canceled
			}
		}
	}
}

func (q *questions) settle(ctx context.Context) error {
	if q.file == nil {
		return nil
	}
	q.extra = q.extra || q.in.Buffered() > 0
	q.in.Reset(q.file)
	return q.paste(func() error { return q.drain(ctx) })
}

// hidden reads one line without echo and drops all that follows it.
func (q *questions) hidden(ctx context.Context, prompt string) (string, error) {
	if q.file == nil {
		return "", errors.New("run this command in a terminal")
	}
	if err := q.settle(ctx); err != nil {
		return "", err
	}
	q.extra = false
	var line secretLine
	err := q.paste(func() error {
		if _, err := fmt.Fprint(q.out, prompt+" "); err != nil {
			return err
		}
		err := q.fill(ctx, &line)
		return errors.Join(err, q.drain(ctx))
	})
	fmt.Fprintln(q.out)
	if err != nil {
		return "", err
	}
	return line.value(), nil
}

func (q *questions) fill(ctx context.Context, line *secretLine) error {
	buffer := make([]byte, maxPaste)
	for ctx.Err() == nil {
		n, err := q.chunk(buffer)
		if err != nil {
			return err
		}
		for i, key := range buffer[:n] {
			done, err := line.add(key)
			if done || err != nil {
				q.extra = q.extra || i+1 < n
				return err
			}
		}
	}
	return ctx.Err()
}

// secretLine is one typed or pasted line. A control character or too much text makes it invalid.
type secretLine struct {
	text []byte
	bad  bool
}

func (l *secretLine) add(key byte) (done bool, err error) {
	switch {
	case key == '\n' || key == '\r':
		return true, nil
	case key == ctrlC:
		return false, context.Canceled
	case key == ctrlD && len(l.text) == 0 && !l.bad:
		return false, io.EOF
	case key == ctrlU:
		*l = secretLine{}
	case key == backspace || key == del:
		l.text = l.text[:max(len(l.text)-1, 0)]
	case key < ' ' || len(l.text) == maxPaste:
		l.bad = true
	default:
		l.text = append(l.text, key)
	}
	return false, nil
}

func (l *secretLine) value() string {
	if l.bad {
		return ""
	}
	return string(l.text)
}
