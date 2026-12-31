package setup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
)

func TestAlpinePackageIsLlamaServer(t *testing.T) {
	got := Package("alpine", "llama-cpp")
	want := []string{"sudo", "apk", "add", "llama-server"}
	if !slices.Equal(got, want) {
		t.Fatalf("Package(alpine, llama-cpp) = %v, want %v", got, want)
	}
}

func TestRuntimePackagesForDistrosAndOnlyOwnBuild(t *testing.T) {
	cases := []struct {
		dist string
		libs []string
		want []string
	}{
		{"arch", []string{"libssl.so.3", "libcrypto.so.3"}, []string{"sudo", "pacman", "-S", "--needed", "openssl-3"}},
		{"fedora", []string{"libssl.so.3", "libgomp.so.1"}, []string{"sudo", "dnf", "install", "libgomp", "openssl3-libs"}},
		{"debian", []string{"libssl.so.3", "libgomp.so.1"}, []string{"sudo", "apt", "install", "libgomp1", "libssl3"}},
		{"ubuntu", []string{"libgomp.so.1"}, []string{"sudo", "apt", "install", "libgomp1"}},
		{"opensuse-tumbleweed", []string{"libgomp.so.1", "libssl.so.3"}, []string{"sudo", "zypper", "install", "libgomp1", "libopenssl3"}},
	}
	for _, tc := range cases {
		pkgs := runtimeLibPackages(tc.dist, tc.libs)
		if len(pkgs) != 1 || !slices.Equal(pkgs[0].Command, tc.want) {
			t.Fatalf("runtimeLibPackages(%q, %v) = %+v, want single command %v", tc.dist, tc.libs, pkgs, tc.want)
		}
		if !pkgs[0].UsesSudo {
			t.Fatalf("runtimeLibPackages(%q): UsesSudo=false", tc.dist)
		}
	}

	// Unknown distro gets plain text with library name and no command.
	unk := runtimeLibPackages("linux", []string{"libgomp.so.1"})
	if len(unk) != 1 || len(unk[0].Command) != 0 || !strings.Contains(unk[0].Package, "libgomp.so.1") {
		t.Fatalf("runtimeLibPackages(unknown) = %+v", unk)
	}

	// Found server on PATH (not our own build) must NOT add missing runtime library steps in Inspect.
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	foundDir := filepath.Join(base, "found")
	if err := os.MkdirAll(foundDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foundDir, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", foundDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	oldCheck := missingLibsFunc
	missingLibsFunc = func(string, []string) []string { return []string{"libgomp.so.1"} }
	defer func() { missingLibsFunc = oldCheck }()
	cfg := &config.Config{Worker: &config.Worker{LlamaFolder: filepath.Join(stateDir, "llama")}}
	plan := Inspect(cfg, stateDir)
	for _, p := range plan.Packages {
		if strings.Contains(p.Package, "libgomp") || strings.Contains(p.Label, "libgomp") {
			t.Fatalf("Inspect added runtime library step for found server: %+v", plan.Packages)
		}
	}
}
