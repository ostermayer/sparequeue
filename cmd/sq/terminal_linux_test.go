package main

import (
	"context"
	"github.com/ostermayer/sparequeue/internal/pool"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func (i *installation) home(name string) string {
	dir := filepath.Join(filepath.Dir(i.binary), name)
	for _, k := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_STATE_HOME", "XDG_CONFIG_HOME"} {
		i.t.Setenv(k, dir)
		if k == "XDG_RUNTIME_DIR" {
			i.t.Setenv(k, filepath.Join(dir, "r"))
		}
	}
	return filepath.Join(dir, "sparequeue")
}
func (i *installation) cleanupHome(name string) {
	i.t.Cleanup(func() {
		i.home(name)
		ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		defer stop()
		_ = exec.CommandContext(ctx, i.binary, "stop").Run()
	})
}

func TestInviteTerminal(t *testing.T) {
	i := install(t)
	root := i.home("h")
	i.cleanupHome("h")
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	i.run("hub", "listen", addr)
	invite := i.console()
	invite.until("Choice")
	invite.send("9\n")
	invite.until("Choose a number from 1 to 2.\r\nChoice [1]")
	invite.send("\n")
	invite.until("Ctrl-C")
	token := ""
	for _, v := range strings.Fields(invite.log) {
		if strings.HasPrefix(v, "sq1.") {
			token = v
		}
	}
	if _, err = pool.ParseInvite(token); err != nil {
		t.Fatal(err)
	}
	w := i.home("w")
	i.cleanupHome("w")
	for _, key := range []string{"llama", "models"} {
		if err = os.MkdirAll(filepath.Join(w, key), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Link(filepath.Join(filepath.Dir(i.binary), "llama/llama-server"), filepath.Join(w, "llama/llama-server")); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(w, "models/local.gguf"), []byte("fake"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		input string
		code  int
	}{
		// What follows must not reach the shell that started sq.
		{"\x03", 130}, {"\x04", 1}, {"\x03id\n", 130}, {"\x04id\n", 1}, {"\x1cid\nid\n", 1}, {"\x1aid\nid\n", 1},
		{"\x13\nid\n", 1}, {strings.Repeat("A", 5000) + "\nid\n", 1}, {"no invite\nid\n\x03id\n", 1},
	} {
		c := i.console("join")
		c.until("Paste the invite:")
		c.echo(false)
		c.send(tc.input)
		c.exit(tc.code)
		c.empty()
	}
	// A paste answers no question: not at once, not when it is longer than the terminal holds, not in pieces.
	for _, extra := range []string{"\n\n\n", "\ny\ny\n", strings.Repeat("\n", 200_000), "\n" + strings.Repeat("y\n", 100_000), "\n|\n|y\n"} {
		no := i.console("join", "sq1.private")
		no.until("Paste the invite:")
		for n, part := range strings.Split(token+extra, "|") {
			if n > 0 {
				time.Sleep(50 * time.Millisecond)
			}
			no.send(part)
		}
		no.until("Join? [y/N]")
		time.Sleep(150 * time.Millisecond)
		if strings.Contains(no.log, token) || strings.Contains(no.log, "sq1.private") {
			t.Fatal("echoed secret")
		}
		if _, err := os.Stat(filepath.Join(w, "pool", "joined.json")); !os.IsNotExist(err) {
			t.Fatal("paste answered Join")
		}
		no.send("\n") // after extra text, Enter alone is No
		no.exit(0)
		if _, err := os.Stat(filepath.Join(w, "pool", "joined.json")); !os.IsNotExist(err) {
			t.Fatal("Enter joined after extra text")
		}
	}
	c := i.console("join")
	c.until("Paste the invite:")
	c.echo(false)
	c.send(token + "\n")
	c.until("Join?")
	c.echo(true)
	c.send("invalid\n")
	c.until("Type y or n.\r\nJoin? [y/N]")
	c.send("y\n")
	c.until("Waiting for approval")
	code := extractJoinCode(t, c.log)
	invite.until("Type the code that it shows")
	invite.send(code + "\n")
	invite.until(" joined.")
	invite.exit(0)
	c.until("Start now?")
	c.send("\n")
	c.until("sq stop")
	if strings.Count(c.log, addr) != 1 || strings.Count(c.log, "Jobs from") != 1 {
		t.Fatal("duplicate disclosure")
	}
	c.exit(0)
	i.home("h")
	t.Chdir(i.repo)
	if err = os.WriteFile("dirty", []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	result := i.run("review", "Check the retry logic")
	if !strings.Contains(result, "Uncommitted") {
		t.Fatal(result)
	}
	name := strings.Fields(result)
	i.until("review result", func() bool {
		i.home("w")
		state := i.run("status")
		i.home("h")
		if strings.Contains(state, "problem") {
			t.Fatal(state)
		}
		return strings.Contains(i.run("show", "--json"), "\"done\"")
	})
	i.run("wait", name[len(name)-1])
	if !strings.Contains(i.run("show"), "1.1") {
		t.Fatal("no finding")
	}
	i.run("pause")
	if !strings.Contains(i.run("status"), "paused") {
		t.Fatal("hub still active")
	}
	i.run("resume")
	another := i.run("invite")
	if len(strings.Fields(another)) != 1 {
		t.Fatal("script output")
	}
	i.home("b")
	i.cleanupHome("b")
	store, err := pool.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	stale, _, _, err := store.CreateInvite("", nil, time.Now().Add(-11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	i.command(1, stale, "join", "-")
	joinedBOut := joinScriptApprove(t, i, root, another)
	if !strings.Contains(joinedBOut, "-2.") {
		t.Fatal("duplicate worker name:", joinedBOut)
	}
	if !strings.Contains(i.run("status"), "llama.cpp") {
		t.Fatal("missing setup hint")
	}

	i.home("h")
	workers, err := store.Workers()
	if err != nil || len(workers) != 2 {
		t.Fatal(err, workers)
	}
	rm := i.console("workers", "remove", workers[1].Name)
	rm.until("[y/N]")
	rm.send("\n")
	rm.exit(0)
	if !strings.Contains(i.run("workers"), workers[1].Name) {
		t.Fatal("removed by default")
	}
	i.run("workers", "remove", workers[1].Name, "--yes")
	wait := i.console("invite")
	wait.until("Ctrl-C")
	wait.send("\x03")
	wait.until("stays valid")
	wait.exit(0)
	if !strings.Contains(i.run("status"), "running") {
		t.Fatal("stopped hub")
	}
	// Adding a worker here, then leaving its pool, must not disable the hub.
	joinScriptApprove(t, i, root, i.run("invite"))
	if !strings.Contains(i.run("pause"), "Hub paused") {
		t.Fatal("partial pause")
	}
	if !strings.Contains(i.run("resume"), "Hub running") {
		t.Fatal("partial resume")
	}
	i.run("leave")
	i.run("stop")
	if !strings.Contains(i.run("start"), "Hub running") {
		t.Fatal("partial restart")
	}
}
