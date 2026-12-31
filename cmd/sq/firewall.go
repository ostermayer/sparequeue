package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/pool"
)

var interfaceName = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$")

type ufwState int

const (
	ufwOff ufwState = iota
	ufwOn
	ufwUnreadable
)

func detectUFW(lookPath func(string) (string, error), readFile func(string) ([]byte, error)) ufwState {
	if _, err := lookPath("ufw"); err != nil {
		return ufwOff
	}
	conf, err := readFile("/etc/ufw/ufw.conf")
	if err != nil {
		if os.IsNotExist(err) {
			return ufwOff
		}
		return ufwUnreadable
	}
	if ufwEnabled(conf) {
		return ufwOn
	}
	return ufwOff
}

func firewallHint(ctx context.Context, out io.Writer, address string) {
	host, port, _ := net.SplitHostPort(address)
	networks, _ := pool.Networks()
	for _, n := range networks {
		ip, _, _ := net.SplitHostPort(n.Address)
		if host == ip {
			firewallCommandsState(ctx, out, n.Interface, host, port, detectUFW(exec.LookPath, os.ReadFile))
			return
		}
	}
}
func firewallCommands(ctx context.Context, out io.Writer, iface, host, port string, ufw bool) {
	st := ufwOff
	if ufw {
		st = ufwOn
	}
	firewallCommandsState(ctx, out, iface, host, port, st)
}
func firewallCommandsState(ctx context.Context, out io.Writer, iface, host, port string, ufw ufwState) {
	if !interfaceName.MatchString(iface) {
		return
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	status := func(name string, args ...string) string {
		cmd := exec.CommandContext(short, name, args...)
		cmd.Env = append(os.Environ(), "LC_ALL=C")
		b, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	switch ufw {
	case ufwOn:
		fmt.Fprintf(out, "UFW is enabled and may block this port. If needed, run sudo ufw allow in on %s to %s port %s proto tcp\n", iface, host, port)
	case ufwUnreadable:
		fmt.Fprintf(out, "UFW is installed (state unreadable without root) and may block this port. If needed, run sudo ufw allow in on %s to %s port %s proto tcp\n", iface, host, port)
	}
	if status("firewall-cmd", "--state") == "running" {
		zone := status("firewall-cmd", "--get-zone-of-interface="+iface)
		if interfaceName.MatchString(zone) && status("firewall-cmd", "--zone="+zone, "--list-interfaces") == iface {
			family := "ipv4"
			if strings.Contains(host, ":") {
				family = "ipv6"
			}
			fmt.Fprintf(out, "For a temporary rule until reload or restart, run sudo firewall-cmd --zone=%s --add-rich-rule='rule family=%s destination address=%s port port=%s protocol=tcp accept'\n", zone, family, host, port)
		}
	}
}

func ufwEnabled(data []byte) bool {
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) == "ENABLED=yes" {
			return true
		}
	}
	return false
}
