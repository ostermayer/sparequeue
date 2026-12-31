//go:build linux

package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (c *console) stopKeysRestored() {
	c.t.Helper()
	var v syscall.Termios
	if err := tty(c.slave, getTTY, &v); err != nil {
		c.t.Fatal("getTTY:", err)
	}
	if v.Cc[syscall.VSUSP] == noKey || v.Cc[syscall.VQUIT] == noKey {
		c.t.Fatalf("stop keys stayed disabled after sq exited: VSUSP=%d VQUIT=%d", v.Cc[syscall.VSUSP], v.Cc[syscall.VQUIT])
	}
}

func TestTerminalGuardHomeInviteJoinAndChild(t *testing.T) {
	i := install(t)
	longPayload := "\x1a\x1c" + strings.Repeat("A", 1200) + "\ntouch RAN\n"

	// 1. Home menu (sq): Ctrl-Z, Ctrl-\, and long pasted text must not stop/kill sq or leak to shell.
	t.Run("home-menu", func(t *testing.T) {
		i.home("tg-home")
		c := i.console()
		c.until("Choice")
		c.send(longPayload)
		c.until("Extra text was ignored")
		c.send("\x03")
		c.exit(130)
		c.empty()
		c.stopKeysRestored()
	})

	// 2. While sq invite waits: Ctrl-Z, Ctrl-\, and long text must not suspend/kill or leak to shell.
	t.Run("invite-wait", func(t *testing.T) {
		i.home("tg-invite")
		i.cleanupHome("tg-invite")
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		i.run("hub", "listen", addr)
		c := i.console("invite")
		c.until("Ctrl-C stops waiting")
		c.send(longPayload)
		time.Sleep(150 * time.Millisecond)
		c.send("\x03")
		c.exit(0)
		c.empty()
		c.stopKeysRestored()
	})

	// 3. sq join - on a terminal with Ctrl-Z, Ctrl-\, and oversized paste: fails cleanly, nothing leaks.
	t.Run("join-stdin", func(t *testing.T) {
		i.home("tg-join")
		c := i.console("join", "-")
		time.Sleep(100 * time.Millisecond)
		c.send(longPayload)
		c.exit(1)
		c.empty()
		c.stopKeysRestored()
	})

	// 4. Child process (package manager in sq setup) leaving unread input behind is drained before exit.
	t.Run("child-leaves-input", func(t *testing.T) {
		i.home("tg-g5")
		fakeBin := t.TempDir()
		// Provide a fake sudo that signals startup and exits 0 without reading stdin.
		if err := os.WriteFile(filepath.Join(fakeBin, "sudo"), []byte("#!/bin/sh\necho FAKE_SUDO_STARTED\n/bin/sleep 0.2\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Copy getconf if present so setup only asks for Bubblewrap (and/or llama).
		if gc, err := filepath.EvalSymlinks("/usr/bin/getconf"); err == nil {
			_ = os.Symlink(gc, filepath.Join(fakeBin, "getconf"))
		}
		// Pre-create a fake managed llama-server so sq setup only prompts for the system package command.
		stateDir := filepath.Join(filepath.Dir(i.binary), "tg-g5", "sparequeue")
		llamaDir := filepath.Join(stateDir, "llama")
		if err := os.MkdirAll(llamaDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(llamaDir, "llama-server"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBin)
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("DISPLAY", "")
		c := i.console("setup")
		c.until("Run ")
		c.send("y\n")
		c.until("FAKE_SUDO_STARTED")
		c.send("cached-sudo-password\ntouch RAN\n")
		c.exit(0)
		c.empty()
		c.stopKeysRestored()
	})
}
