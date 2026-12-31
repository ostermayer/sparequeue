package main

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"
	"unsafe"
)

// asks reports whether the command reads the terminal, so that a user can
// paste text into it.
func (c command) asks() bool {
	switch c.action {
	case "home", "join", "invite", "setup", "start", "model", "models", "workers", "worker", "history", "leave", "ui":
		return true
	}
	return c.brief == "-"
}

func (c command) guarded(ctx context.Context, out io.Writer) error {
	if c.asks() {
		defer guardTerminal(os.Stdin)()
		return c.execute(ctx, out)
	}
	err := c.execute(ctx, out)
	if (ctx.Err() != nil || errors.Is(err, context.Canceled)) && isTerminal(os.Stdin) {
		_ = dialog(os.Stdin, io.Discard).settle(context.Background())
	}
	return err
}

// guardTerminal covers a whole command, also the time between two questions
// and an early error. Ctrl-Z and Ctrl-\ inside pasted text would end or stop
// sq, and the shell would run the rest. They are plain text until the
// returned function has dropped all waiting input. Ctrl-C still cancels.
func guardTerminal(file *os.File) func() {
	var old syscall.Termios
	if !inForeground(file) || tty(file, getTTY, &old) != nil {
		return func() {}
	}
	guarded := old
	for _, key := range stopKeys {
		guarded.Cc[key] = noKey
	}
	if tty(file, setTTY, &guarded) != nil {
		return func() {}
	}
	return func() {
		_ = dialog(file, io.Discard).settle(context.Background())
		_ = tty(file, flushTTY, &old)
	}
}

// A background process that changes the terminal would be stopped.
func inForeground(file *os.File) bool {
	var group int32
	_, _, err := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), syscall.TIOCGPGRP, uintptr(unsafe.Pointer(&group)))
	return err == 0 && int(group) == syscall.Getpgrp()
}
