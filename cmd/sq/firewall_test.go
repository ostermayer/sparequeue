package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirewallHints(t *testing.T) {
	d := t.TempDir()
	t.Setenv("PATH", d)
	for name, body := range map[string]string{
		"firewall-cmd": `case "$1" in
 --state) echo running ;;
 --get-zone-of-interface=eth0) echo home ;;
 --zone=home) test "$2" = --list-interfaces && echo eth0 ;;
 *) exit 1 ;;
esac`,
	} {
		if err := os.WriteFile(filepath.Join(d, name), []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	firewallCommands(t.Context(), &b, "eth0", "10.0.0.5", "7429", true)
	for _, want := range []string{"sudo ufw allow in on eth0 to 10.0.0.5 port 7429 proto tcp", "temporary", "--zone=home", "destination address=10.0.0.5 port port=7429 protocol=tcp"} {
		if !strings.Contains(b.String(), want) {
			t.Error(b.String())
		}
	}
	b.Reset()
	firewallCommands(t.Context(), &b, "a;bad", "10.0.0.5", "7429", true)
	if b.Len() != 0 {
		t.Fatal("unsafe interface")
	}
}
