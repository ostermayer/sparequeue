package sandbox

import "errors"

func startInNamespace(string) error { return errors.New("macOS has no namespaces") }

func systemProbes(p *Places, _ string) []probe {
	return []probe{
		{"becoming another program", "exec", "/usr/bin/true"},
		{"starting another program", "start", "/usr/bin/true"},
		{"a link in place of its socket", "replace", p.Spec.Socket},
		{"removing its temporary folder", "rmdir", p.Spec.Scratch},
		{"the name service", "connect", "/private/var/run/mDNSResponder"},
	}
}

const abstractSockets = false

func namespaceFailure(output string) string { return output }

func (*tester) namespaceControl() (int, string) { return exitOther, "not a Linux host" }
