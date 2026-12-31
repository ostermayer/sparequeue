package worker

import (
	"errors"
	"os/exec"
	"syscall"
	"time"
)

// Keep the model and its helpers in their own group. A launcher can exit
// first, and a surviving child can keep its output descriptors open.
func (m *model) startGroup(command *exec.Cmd) error {
	command.Stdout, command.Stderr = &m.log, &m.log
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGTERM) }
	command.WaitDelay = stopTimeout
	if err := command.Start(); err != nil {
		return err
	}
	go func() {
		_ = command.Wait()
		m.groupErr = clearGroup(command.Process.Pid)
		close(m.done)
	}()
	return nil
}

func clearGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	// Allow the parent of a killed process time to reap it.
	deadline := time.Now().Add(2 * time.Second)
	for err == nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		err = syscall.Kill(-pid, 0)
	}
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("a model process group still exists after shutdown")
}
