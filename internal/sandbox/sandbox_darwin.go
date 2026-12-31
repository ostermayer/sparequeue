package sandbox

import (
	"context"
	"os/exec"
	"syscall"
)

// Command starts program in the sandbox. more names files that it can also read: only the probes need that.
func Command(ctx context.Context, spec Spec, more []string, program string, arguments ...string) (*exec.Cmd, error) {
	readable, err := spec.readable(more)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, "/bin/sh", append(append(seatbeltFlags(spec, readable, program), program), arguments...)...)
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + spec.Scratch, "TMPDIR=" + spec.Scratch, "LC_ALL=C"}
	return command, nil
}

// Writable is the folder outside the memory in which the model can write.
func Writable(spec Spec) string { return spec.Scratch }

// PrivateSocket returns the socket itself. The profile doesn't let the model remove or replace it.
func PrivateSocket(spec Spec, _ string) (string, error) {
	return spec.Socket, mustBeSocket(spec.Socket)
}

// llamaProofFiles returns the exact literal server/library paths allowed on macOS.
func llamaProofFiles(spec Spec) []string { return spec.macLlamaFiles() }

// systemFacts change when the system could treat the sandbox differently. The profile is part of this program.
func systemFacts(_ Spec) ([]string, error) {
	build, err := exec.Command("/usr/bin/sw_vers", "-buildVersion").Output()
	return []string{string(build)}, err
}

// blocked are the errors with which this sandbox stops a probe.
var blocked = []error{syscall.EPERM, syscall.EACCES}
