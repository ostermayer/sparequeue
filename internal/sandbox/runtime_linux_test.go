package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRuntimeUsesSelectedFiles(t *testing.T) {
	spec, _ := testSpec(t)
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	flags, err := bwrapFlags(spec, []string{own})
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--unshare-all", "--unshare-user", "--disable-userns", "--clearenv", own, spec.Server()} {
		if !slices.Contains(flags, flag) {
			t.Errorf("missing %q", flag)
		}
	}
	for _, path := range []string{"/usr", "/usr/lib", "/lib", "/lib64", "/bin", "/nix/store", "/gnu/store"} {
		if slices.Contains(flags, path) {
			t.Errorf("shared %s", path)
		}
	}
}

func TestLoaderPaths(t *testing.T) {
	r := &runtimeFiles{dirs: []string{"/lib", "/lib64", "/usr/lib/x86_64-linux-gnu"}}
	for _, path := range []string{"/lib/ld-musl-aarch64.so.1", "/lib64/ld-linux-x86-64.so.2",
		"/nix/store/abc-glibc/lib/ld-linux-aarch64.so.1", "/gnu/store/abc-glibc/lib/libc.so.6", "/usr/lib/x86_64-linux-gnu/libc.so.6"} {
		if !r.allowed(path) {
			t.Error(path)
		}
	}
	for _, path := range []string{"/home/user/file", "/etc/file", "/gnu/store-x/file", "/nix/store/../../other", "relative"} {
		if r.allowed(path) {
			t.Error(path)
		}
	}
}

func TestLauncherInterpreter(t *testing.T) {
	spec, _ := testSpec(t)
	shell := filepath.Join(spec.Llama, "sh")
	if err := os.WriteFile(shell, []byte("placeholder"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(spec.Server(), []byte("#!"+shell+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if !runtimeFor(spec, nil).paths[shell] {
		t.Error("missing interpreter")
	}
}

func TestNamespaceGuidance(t *testing.T) {
	for name, value := range map[string]string{"kernel/apparmor_restrict_unprivileged_userns": "1",
		"kernel/unprivileged_userns_clone": "0", "user/max_user_namespaces": "0"} {
		read := func(key string) string {
			if key == name {
				return value
			}
			return ""
		}
		message := namespaceHint("bwrap: Creating new namespace failed: Operation not permitted", read)
		if !strings.Contains(message, namespaceHelp) || strings.Contains(name, "apparmor") != strings.Contains(message, "AppArmor") {
			t.Error(message)
		}
		if got := namespaceHint("execvp: No such file", read); strings.Contains(got, namespaceHelp) {
			t.Error(got)
		}
	}
}
