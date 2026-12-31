package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

type console struct {
	t             *testing.T
	master, slave *os.File
	log           string
	data          chan string
	cmd           *exec.Cmd
}

func (i *installation) console(args ...string) *console {
	t := i.t
	f, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	var n uint32
	for _, op := range []uintptr{syscall.TIOCSPTLCK, syscall.TIOCGPTN} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), op, uintptr(unsafe.Pointer(&n))); e != 0 {
			t.Fatal(e)
		}
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(i.ctx, i.binary, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &console{t: t, master: f, slave: slave, cmd: cmd, data: make(chan string, 100)}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
		slave.Close()
		f.Close()
	})
	go func() {
		defer close(c.data)
		b := make([]byte, 4096)
		for {
			n, err := f.Read(b)
			if err != nil {
				return
			}
			c.data <- string(b[:n])
		}
	}()
	return c
}
func (c *console) until(part string) {
	c.t.Helper()
	timeout := time.After(20 * time.Second)
	for !strings.Contains(c.log, part) {
		select {
		case s, ok := <-c.data:
			if !ok {
				c.t.Fatal("closed before", part, c.log)
			}
			c.log += s
		case <-timeout:
			c.t.Fatal("missing", part, c.log)
		}
	}
}
func (c *console) send(s string) {
	if _, err := c.master.WriteString(s); err != nil {
		c.t.Fatal(err)
	}
}
func (c *console) echo(want bool) {
	var v syscall.Termios
	if err := tty(c.slave, getTTY, &v); err != nil || (v.Lflag&syscall.ECHO != 0) != want {
		c.t.Fatal("echo", want, err)
	}
}
func (c *console) exit(code int) {
	c.t.Helper()
	_ = c.cmd.Wait()
	if c.cmd.ProcessState.ExitCode() != code {
		c.t.Fatal("exit", c.cmd.ProcessState, c.log)
	}
	c.echo(true)
}

// empty fails if the shell would find input that sq left behind.
func (c *console) empty() {
	c.t.Helper()
	q := dialog(c.slave, io.Discard)
	if err := q.settle(c.t.Context()); err != nil || q.extra {
		c.t.Fatal("left input for the shell", err)
	}
}
