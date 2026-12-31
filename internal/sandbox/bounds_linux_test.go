package sandbox

import (
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSocketFolderAndLimits(t *testing.T) {
	s, p := testSpec(t)
	l, err := net.Listen("unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := PrivateSocket(s, filepath.Join(p.Run, "private")); err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), s, nil, s.Server())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(cmd.Args, " "), "ulimit -n") {
		t.Error("no descriptor limit")
	}
	if slices.Contains(gpuFlags(), "/sys") {
		t.Error("exposed all sysfs")
	}
}

func TestOnlyPrivateSocketRemains(t *testing.T) {
	s, p := testSpec(t)
	l, err := net.Listen("unix", s.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	private, err := PrivateSocket(s, filepath.Join(p.Run, "private"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Dir(s.Socket)); !os.IsNotExist(err) {
		t.Error("socket directory still reachable")
	}
	conn, err := net.Dial("unix", private)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}
