package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestEmptyWorkers(t *testing.T) {
	var out bytes.Buffer
	err := (command{sub: "workers"}).runPoolHub(t.Context(), config.Paths{State: t.TempDir()}, nil, &out)
	if err != nil || !strings.Contains(out.String(), "sq invite") || strings.Contains(out.String(), "WORKER") {
		t.Fatal(err, out.String())
	}
}
func TestFirewallConfig(t *testing.T) {
	for _, line := range []string{"# ENABLED=yes", "ENABLED=no", "ENABLED=yesno", "INVALID_ENABLED=yes"} {
		if ufwEnabled([]byte(line)) {
			t.Fatal(line)
		}
	}
	if !ufwEnabled([]byte("# config\nENABLED=yes\n")) {
		t.Fatal("missing ufw warning")
	}
}
