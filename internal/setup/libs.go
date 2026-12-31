package setup

import (
	"runtime"
	"slices"
	"strings"

	"github.com/ostermayer/sparequeue/internal/sandbox"
)

var managedRuntimeLibs = []string{"libssl.so.3", "libcrypto.so.3", "libgomp.so.1"}

var missingLibsFunc = sandbox.MissingLibraries

// MissingRuntimePackages checks shared libraries needed by SpareQueue's managed
// llama.cpp build and returns system package steps for missing ones.
func MissingRuntimePackages(dist, llamaDir string) []SystemPackage {
	if runtime.GOOS != "linux" {
		return nil
	}
	var fixed []string
	if llamaDir == "" {
		fixed = managedRuntimeLibs
	}
	missing := missingLibsFunc(llamaDir, fixed)
	if len(missing) == 0 {
		return nil
	}
	return runtimeLibPackages(dist, missing)
}

func runtimeLibPackages(dist string, missing []string) []SystemPackage {
	var pkgNames []string
	var unknown []string
	for _, lib := range missing {
		if pkg := libPackageName(dist, lib); pkg != "" {
			if !slices.Contains(pkgNames, pkg) {
				pkgNames = append(pkgNames, pkg)
			}
		} else if !slices.Contains(unknown, lib) {
			unknown = append(unknown, lib)
		}
	}
	slices.Sort(pkgNames)
	slices.Sort(unknown)
	var out []SystemPackage
	if len(pkgNames) > 0 {
		cmd := packageCommand(dist, pkgNames)
		joined := strings.Join(pkgNames, " ")
		out = append(out, SystemPackage{
			Label:    strings.Join(pkgNames, ", "),
			Package:  joined,
			Command:  cmd,
			UsesSudo: len(cmd) > 0 && cmd[0] == "sudo",
		})
	}
	for _, lib := range unknown {
		out = append(out, SystemPackage{Label: lib, Package: lib})
	}
	return out
}

func libPackageName(dist, lib string) string {
	switch dist {
	case "arch", "manjaro", "omarchy":
		switch lib {
		case "libssl.so.3", "libcrypto.so.3":
			return "openssl-3"
		case "libgomp.so.1":
			return "gcc-libs"
		}
	case "debian", "ubuntu", "linuxmint":
		switch lib {
		case "libssl.so.3", "libcrypto.so.3":
			return "libssl3" // newer releases provide this name with libssl3t64
		case "libgomp.so.1":
			return "libgomp1"
		}
	case "fedora", "rhel", "centos":
		switch lib {
		case "libssl.so.3", "libcrypto.so.3":
			return "openssl3-libs"
		case "libgomp.so.1":
			return "libgomp"
		}
	case "suse", "opensuse", "opensuse-tumbleweed", "opensuse-leap":
		switch lib {
		case "libssl.so.3", "libcrypto.so.3":
			return "libopenssl3"
		case "libgomp.so.1":
			return "libgomp1"
		}
	}
	return ""
}
