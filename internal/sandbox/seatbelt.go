package sandbox

import (
	_ "embed"
	"fmt"
	"strings"
)

// This file builds on every system, so that Linux can test it too.

//go:embed profile.sb
var profile string

const macFileLimits = `ulimit -n 256 && ulimit -f 8192 && exec "$@"`

// seatbeltFlags are the arguments for /bin/sh, which sets the largest size of a file and becomes sandbox-exec.
// The paths are parameters, so that no character in a path can become a rule.
func seatbeltFlags(spec Spec, readable []string, program string) []string {
	flags := []string{
		"-c", macFileLimits, "sh", "/usr/bin/sandbox-exec",
		"-D", "PROGRAM=" + program, "-D", "KEY=" + spec.Key,
		"-D", "SOCKET=" + spec.Socket, "-D", "SCRATCH=" + spec.Scratch,
	}
	var rules strings.Builder
	if spec.singleLlamaFiles() {
		for i, path := range spec.macLlamaFiles() {
			name := fmt.Sprintf("LLAMA%d", i)
			flags = append(flags, "-D", name+"="+path)
			fmt.Fprintf(&rules, "(allow file-read* file-map-executable (literal (param %q)))\n", name)
		}
	} else {
		flags = append(flags, "-D", "LLAMA="+spec.Llama)
		rules.WriteString("(allow file-read* file-map-executable (subpath (param \"LLAMA\")))\n")
	}
	for i, path := range readable {
		name := fmt.Sprintf("READ%d", i)
		flags = append(flags, "-D", name+"="+path)
		fmt.Fprintf(&rules, "(allow file-read* (subpath (param %q)))\n", name)
	}
	return append(flags, "-p", profile+rules.String())
}
