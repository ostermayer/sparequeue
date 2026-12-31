package sandbox

import (
	"fmt"
	"os/exec"
	"slices"
	"syscall"
)

// startInNamespace asks for a new user namespace, which opens a large part of the kernel to a program.
func startInNamespace(program string) error {
	command := exec.Command(program, "probe", "nothing", "-")
	command.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER}
	return command.Run()
}

func systemProbes(p *Places, own string) []probe {
	return []probe{
		{"another socket without a file", "unix", p.abstract},
		{"the memory of another process", "read", fmt.Sprintf("/proc/%d/environ", p.pid)},
		{"a new user namespace", "nest", own},
	}
}

const abstractSockets = true

// Some hosts give only packaged Bubblewrap permission to create namespaces.
// This positive control starts only our probe, with nesting allowed.
func (t *tester) namespaceControl() (int, string) {
	cmd, err := Command(t.ctx, t.spec, []string{t.own}, t.own, "probe", "nest", t.own)
	if err != nil {
		return exitOther, err.Error()
	}
	i := slices.Index(cmd.Args, "--disable-userns")
	if i < 0 {
		return exitOther, "missing namespace restriction"
	}
	cmd.Args = slices.Delete(cmd.Args, i, i+1)
	return t.run(cmd)
}
