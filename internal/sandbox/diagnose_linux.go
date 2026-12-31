package sandbox

import (
	"os"
	"strings"
)

const namespaceHelp = "See docs/setup-linux.md#user-namespaces."

func namespaceFailure(output string) string {
	read := func(path string) string {
		data, _ := os.ReadFile("/proc/sys/" + path)
		return strings.TrimSpace(string(data))
	}
	return namespaceHint(output, read)
}

func namespaceHint(output string, read func(string) string) string {
	lower := strings.ToLower(output)
	if !strings.Contains(lower, "namespace") && !strings.Contains(lower, "operation not permitted") &&
		!strings.Contains(lower, "permission denied") && !strings.Contains(lower, "userns") {
		return output
	}
	var reason string
	switch {
	case read("user/max_user_namespaces") == "0":
		reason = "The kernel sets user.max_user_namespaces to zero."
	case read("kernel/unprivileged_userns_clone") == "0":
		reason = "The kernel disables unprivileged user namespaces."
	case read("kernel/apparmor_restrict_unprivileged_userns") == "1":
		reason = "AppArmor restricts unprivileged user namespaces. Check the denial log for bwrap."
	default:
		reason = "Check user namespace support, kernel policy and container limits."
	}
	return output + " " + reason + " " + namespaceHelp
}
