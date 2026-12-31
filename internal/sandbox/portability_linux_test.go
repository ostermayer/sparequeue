package sandbox

import (
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRejectSpecialInputs(t *testing.T) {
	d := t.TempDir()
	l, err := net.Listen("unix", filepath.Join(d, "test.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if hashFolder(t.Context(), io.Discard, d) == nil {
		t.Error("accepted a socket")
	}
}

func TestExternalServerAndOrigin(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("needs a native C compiler")
	}
	s, _ := testSpec(t)
	d := t.TempDir()
	lib := filepath.Join(d, "lib")
	if err := os.Mkdir(lib, 0700); err != nil {
		t.Fatal(err)
	}
	build := func(code string, args ...string) {
		cmd := exec.Command(cc, append([]string{"-x", "c", "-"}, args...)...)
		cmd.Stdin = strings.NewReader(code)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	so := filepath.Join(lib, "libfixture.so")
	program := filepath.Join(d, "real")
	build("int sample(void){return 0;}", "-fPIC", "-shared", "-o", so)
	build("int sample(void); int main(){return sample();}", "-L"+lib, "-lfixture", "-Wl,-rpath,$ORIGIN/lib", "-o", program)
	if err := os.Remove(s.Server()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(program, s.Server()); err != nil {
		t.Fatal(err)
	}
	r := runtimeFor(s, nil)
	if !r.paths[program] || !r.paths[so] || slices.Contains(r.flags(), lib) {
		t.Fatal(r.paths)
	}
	if err := os.Remove(s.Server()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Server(), []byte("#!/usr/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(program, filepath.Join(s.Llama, ".wrapped")); err != nil {
		t.Fatal(err)
	}
	r = runtimeFor(s, nil)
	if !r.paths["/usr/bin/sh"] || !r.paths[filepath.Join(s.Llama, ".wrapped")] {
		t.Error("wrapper missing")
	}
}

func TestShellLimit(t *testing.T) {
	for _, name := range []string{"/bin/sh", "bash", "dash"} {
		shell, err := exec.LookPath(name)
		if err != nil {
			continue
		}
		cmd := exec.Command(shell, "-c", fileLimits, "sh", "cat", "/proc/self/limits")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "268435456") {
			t.Errorf("%s: %v %s", name, err, out)
		}
	}
}

func TestLinkedLibraryOutsideSearch(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	outside := filepath.Join(other, "external")
	if err := os.WriteFile(outside, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "libthing.so")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	r := runtimeFiles{dirs: []string{dir}}
	if r.allowed(link) {
		t.Fatal("allowed unlisted target")
	}
}

func TestNamespaceControl(t *testing.T) {
	needSandbox(t)
	s, _ := testSpec(t)
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	x := tester{spec: s, own: own, ctx: t.Context()}
	if code, out := x.namespaceControl(); code != exitWorked {
		t.Fatalf("control %d %s", code, out)
	}
	if code, out := x.inside(probe{"namespace", "nest", own}); code != exitBlocked {
		t.Fatalf("restricted %d %s", code, out)
	}
}

func TestManifestChecks(t *testing.T) {
	d := t.TempDir()
	r := runtimeFiles{paths: map[string]bool{}, dirs: []string{d}}
	path := filepath.Join(d, "driver.json")
	if err := os.Symlink(filepath.Join(d, "missing"), path); err != nil {
		t.Fatal(err)
	}
	r.manifest(path, true)
	if r.paths[path] {
		t.Error("missing manifest mounted")
	}
	os.Remove(path)
	if err := os.WriteFile(path, []byte(`{"ICD":{"library_path":"./driver.so"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	so := filepath.Join(d, "driver.so")
	if err := os.WriteFile(so, []byte("lib"), 0600); err != nil {
		t.Fatal(err)
	}
	r.manifest(path, true)
	if !r.paths[path] || !r.paths[so] {
		t.Error(r.paths)
	}
}

func TestLoaderConfigIncludes(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "ld.so.conf")
	inc := filepath.Join(dir, "more.conf")
	if err := os.WriteFile(conf, []byte("include *.conf\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inc, []byte("/opt/lib:/opt/other # musl\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r := runtimeFiles{}
	r.searchConfig(conf, map[string]bool{})
	if !slices.Equal(r.dirs, []string{"/opt/lib", "/opt/other"}) {
		t.Fatal(r.dirs)
	}
}

func TestSystemLibraryAlternatives(t *testing.T) {
	d := t.TempDir()
	root := filepath.Join(d, "lib")
	nested := filepath.Join(root, "arch", "nvidia", "current")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "arch", "libcuda.so.1")
	alt := filepath.Join(d, "alternatives")
	if err := os.Symlink(alt, link); err != nil {
		t.Fatal(err)
	}
	r := runtimeFiles{dirs: []string{root, filepath.Dir(link)}, system: []string{root}}
	for _, dir := range []string{nested, root + "-outside"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, "libcuda.so.1")
		if err := os.WriteFile(dest, []byte("lib"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dest, alt); err != nil {
			t.Fatal(err)
		}
		if r.allowed(link) != (dir == nested) {
			t.Fatal(dest)
		}
		if err := os.Remove(alt); err != nil {
			t.Fatal(err)
		}
	}
}
