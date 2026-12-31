package worker

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestStopModelGroup(t *testing.T) {
	for _, mode := range []string{"normal", "ignore-term"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			leader := exec.CommandContext(ctx, "sleep", "60")
			m := &model{done: make(chan struct{})}
			if err := m.startGroup(leader); err != nil {
				t.Fatal(err)
			}
			pid := leader.Process.Pid
			// Keep the test as the parent so it can reap both processes.
			script := "echo ready; exec sleep 60"
			if mode == "ignore-term" {
				script = "trap '' TERM; " + script
			}
			child := exec.Command("/bin/sh", "-c", script)
			child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pid}
			stdout, err := child.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer child.Process.Kill()
			if !bufio.NewScanner(stdout).Scan() {
				t.Fatal("child failed")
			}
			end := make(chan struct{})
			go func() { child.Wait(); close(end) }()
			cancel()
			<-m.done
			if m.groupErr != nil {
				t.Error(m.groupErr)
			}
			select {
			case <-end:
			case <-time.After(time.Second):
				child.Process.Kill()
				<-end
				t.Fatal("group member still running")
			}
			if err := syscall.Kill(-pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatal("group remains", err)
			}
		})
	}
}
