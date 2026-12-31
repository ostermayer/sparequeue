package setup

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type Build struct {
	Name   string
	Size   int64
	SHA256 string
}

func Distribution() string {
	b, _ := os.ReadFile("/etc/os-release")
	fields := map[string]string{}
	for line := range strings.SplitSeq(string(b), "\n") {
		k, v, _ := strings.Cut(line, "=")
		fields[k] = strings.Trim(v, "\"'")
	}
	for _, d := range strings.Fields(fields["ID"] + " " + fields["ID_LIKE"]) {
		if Package(d, "git") != nil {
			return d
		}
	}
	return runtime.GOOS
}
func Package(d, name string) []string {
	if !slices.Contains([]string{"git", "bubblewrap", "wl-clipboard", "xclip", "llama-cpp"}, name) {
		return nil
	}
	if d == "alpine" && name == "llama-cpp" {
		name = "llama-server"
	}
	return packageCommand(d, []string{name})
}

func packageCommand(d string, names []string) []string {
	if len(names) == 0 {
		return nil
	}
	switch d {
	case "arch", "manjaro", "omarchy":
		return append([]string{"sudo", "pacman", "-S", "--needed"}, names...)
	case "debian", "ubuntu", "linuxmint":
		return append([]string{"sudo", "apt", "install"}, names...)
	case "fedora", "rhel", "centos":
		return append([]string{"sudo", "dnf", "install"}, names...)
	case "suse", "opensuse", "opensuse-tumbleweed", "opensuse-leap":
		return append([]string{"sudo", "zypper", "install"}, names...)
	case "alpine":
		return append([]string{"sudo", "apk", "add"}, names...)
	case "nixos":
		cmd := []string{"nix", "profile", "install"}
		for _, n := range names {
			cmd = append(cmd, "nixpkgs#"+n)
		}
		return cmd
	case "darwin":
		if len(names) == 1 && names[0] == "git" {
			return []string{"xcode-select", "--install"}
		}
	}
	return nil
}
func Compatible(d, version string) bool {
	if d == "alpine" || d == "nixos" {
		return false
	}
	major, minor, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(version), "glibc "), ".")
	n, e := strconv.Atoi(minor)
	return ok && e == nil && major == "2" && n >= 34
}
func SystemBuild() (Build, error) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		return builds["macos-arm64"], nil
	}
	if runtime.GOOS != "linux" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		return Build{}, errors.New("set worker.llama_folder to a native llama.cpp build")
	}
	v, _ := exec.Command("getconf", "GNU_LIBC_VERSION").Output()
	dist := Distribution()
	if !Compatible(dist, string(v)) {
		if cmd := Package(dist, "llama-cpp"); len(cmd) > 0 {
			return Build{}, errors.New("official Linux binaries cannot run on this system; install with: " + strings.Join(cmd, " ") + " (or set worker.llama_folder)")
		}
		return Build{}, errors.New("official Linux binaries cannot run on this system; install llama.cpp with your package manager or set worker.llama_folder in config.json")
	}
	arch := "x64"
	if runtime.GOARCH == "arm64" {
		arch = "arm64"
	}
	gpu := false
	for _, pattern := range []string{"/dev/dri/renderD*", "/dev/nvidia[0-9]*"} {
		if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
			gpu = true
		}
	}
	if gpu {
		for _, pattern := range []string{"/usr/lib/libvulkan.so.1", "/usr/lib64/libvulkan.so.1", "/usr/lib/*-linux-gnu/libvulkan.so.1"} {
			if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
				return builds["ubuntu-vulkan-"+arch], nil
			}
		}
	}
	return builds["ubuntu-"+arch], nil
}
