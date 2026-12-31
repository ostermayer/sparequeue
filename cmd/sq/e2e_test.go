package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/kind"
	"github.com/ostermayer/sparequeue/internal/llm"
	"github.com/ostermayer/sparequeue/internal/queue"
	"github.com/ostermayer/sparequeue/internal/worker"
)

type installation struct {
	t                   *testing.T
	ctx                 context.Context
	binary, repo, brief string
	paths               config.Paths
}

func install(t *testing.T) *installation {
	t.Helper()
	program := "bwrap"
	if runtime.GOOS == "darwin" {
		program = "/usr/bin/sandbox-exec"
	}
	if _, err := exec.LookPath(program); err != nil {
		if os.Getenv("SPAREQUEUE_NEED_SANDBOX") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	folder, err := os.MkdirTemp("", "e")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(folder) })
	base, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) string { return filepath.Join(base, s) }
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	t.Cleanup(cancel)
	i := &installation{t: t, ctx: ctx, binary: at("sq-bin"), repo: at("repo"), brief: at("brief")}
	for src, dst := range map[string]string{".": i.binary, "../../internal/fake/llama-server": at("llama/llama-server")} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", dst, src)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %s %v", src, data, err)
		}
	}
	t.Setenv("HOME", base)
	t.Setenv("XDG_CONFIG_HOME", at("c"))
	t.Setenv("XDG_STATE_HOME", at("s"))
	t.Setenv("XDG_RUNTIME_DIR", at("r"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if i.paths, err = config.DefaultPaths(); err != nil {
		t.Fatal(err)
	}
	kinds := kind.Folder(i.paths)
	for _, folder := range []string{i.repo, kinds} {
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{
		Hub:    &config.Hub{Workers: []config.Machine{{Name: "worker-1"}}},
		Worker: &config.Worker{Name: "worker-1", LlamaFolder: at("llama"), Model: at("local.gguf"), Arguments: []string{"--fake-hold-second"}},
	}
	err = errors.Join(files.WriteJSON(i.paths.Config, cfg),
		files.Write(cfg.Worker.Model, []byte("fake")),
		files.Write(i.brief, []byte("Check each return.")),
		files.Write(at("repo/main.go"), []byte("package main\nfunc main() {\n}\n")),
		files.WriteJSON(filepath.Join(kinds, "summary.json"), kind.Kind{Name: "summary", Instructions: "Summarize.", Result: kind.Text, NeedsCode: true, Tools: []string{"read"}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "main.go"}, {"-c", "user.name=test", "-c", "user.email=test@example.org", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture"}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = i.repo
		if data, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fixture: %s %v", data, err)
		}
	}
	return i
}

func (i *installation) command(want int, input string, args ...string) string {
	i.t.Helper()
	cmd := exec.CommandContext(i.ctx, i.binary, args...)
	cmd.Stdin = strings.NewReader(input)
	data, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != want {
		i.t.Fatalf("sq %v: want exit %d, got %v\n%s", args, want, err, data)
	}
	return string(data)
}

func (i *installation) run(args ...string) string {
	i.t.Helper()
	return i.command(0, "", args...)
}

// Join each foreground process before reading its log or starting a replacement.
func (i *installation) start(args ...string) func(bool) {
	i.t.Helper()
	var log bytes.Buffer
	cmd := exec.CommandContext(i.ctx, i.binary, args...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		i.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	stopped := false
	stop := func(signal bool) {
		if stopped {
			return
		}
		stopped = true
		if signal {
			_ = cmd.Process.Signal(os.Interrupt)
		}
		select {
		case err := <-done:
			if err != nil {
				i.t.Errorf("%v: %v\n%s", args, err, log.String())
			}
		case <-time.After(25 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			i.t.Errorf("%v did not stop\n%s", args, log.String())
		}
	}
	i.t.Cleanup(func() { stop(true) })
	return stop
}

func (i *installation) until(what string, ready func() bool) {
	i.t.Helper()
	for deadline := time.Now().Add(90 * time.Second); time.Now().Before(deadline); {
		if ready() {
			return
		}
		if i.ctx.Err() != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	i.t.Fatal("waiting for " + what)
}

func (i *installation) show(name string) queue.Job {
	i.t.Helper()
	var j queue.Job
	raw := i.run("show", "--json", name)
	if err := json.Unmarshal([]byte(raw), &j); err != nil || j.Name != name {
		i.t.Fatalf("%v: %s", err, raw)
	}
	return j
}

func TestLocalQueue(t *testing.T) {
	i := install(t)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		_ = hub.Stop(ctx, i.paths)
		_ = worker.AskStop(ctx, i.paths)
	})
	ready := func() bool {
		status, err := worker.AskStatus(i.ctx, i.paths)
		return err == nil && status.Hub && status.State == llm.Available
	}
	i.run("start")
	i.until("local worker", ready)
	if !strings.Contains(i.run("status"), "available") {
		t.Fatal("worker status")
	}
	i.run("add", "--model", "local", "check", i.repo, "HEAD", i.brief)
	i.until("saved step", func() bool {
		j := i.show("check")
		return len(j.Sessions) == 1 && j.Sessions[0].Steps > 0
	})
	i.run("stop")

	paused := i.show("check")
	if paused.Phase != queue.Waiting || paused.Sessions[0].Ended {
		t.Fatalf("pause: %+v", paused)
	}
	i.command(0, "Write a short answer.", "add", "--kind", "task", "plain", "-")
	i.run("add", "--kind", "summary", "custom", i.repo, "HEAD", i.brief)
	cfg, err := config.Load(i.paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Worker.Arguments = nil
	if err := files.WriteJSON(i.paths.Config, cfg); err != nil {
		t.Fatal(err)
	}
	i.run("start")
	i.until("replacement worker", ready)
	if !strings.Contains(i.run("wait", "check"), "1.1") {
		t.Fatal("missing finding")
	}
	i.run("mark", "check", "1.1", "wrong", "checked")
	j := i.show("check")
	if j.Phase != queue.Done || len(j.Sessions) != 1 || j.Sessions[0].Steps != 7 || !j.Sessions[0].Started.Equal(paused.Sessions[0].Started) || len(j.Sessions[0].Findings) != 1 || j.Sessions[0].Findings[0].Verdict != queue.Wrong {
		t.Fatalf("resume: %+v", j)
	}
	for _, name := range []string{"plain", "custom"} {
		i.run("wait", name)
		i.run("mark", name, "good")
		j := i.show(name)
		if (j.Revision == "") != (name == "plain") || len(j.Sessions) != 1 || j.Sessions[0].Verdict != queue.Good || !strings.Contains(i.run("show", name), "A short answer.") {
			t.Fatalf("text: %+v", j)
		}
	}
	if !strings.Contains(i.run("list"), "custom") || !strings.Contains(i.run("kinds"), "summary") {
		t.Fatal("missing custom job or kind")
	}
	i.run("retry", "plain")
	i.run("wait", "plain")
	if len(i.show("plain").Sessions) != 2 {
		t.Fatal("retry did not keep the old session")
	}
	i.run("remove", "plain")
	i.command(1, "", "show", "plain")
	i.run("stop")

}
