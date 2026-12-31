//go:build linux

package sandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func TestMissingLibrariesFixedAndELF(t *testing.T) {
	// Fixed list mode (before first download): nonexistent library reported; standard libc found.
	got := MissingLibraries("", []string{"libnonexistent_sparequeue_d1.so.9", "libc.so.6"})
	if !slices.Equal(got, []string{"libnonexistent_sparequeue_d1.so.9"}) {
		t.Fatalf("MissingLibraries(fixed) = %v, want [libnonexistent_sparequeue_d1.so.9]", got)
	}

	// ELF inspection mode: build a real tiny ELF linked against a fake soname that does not exist on disk.
	cc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc not available to build ELF test fixture")
	}
	dir := t.TempDir()
	libSrc := filepath.Join(dir, "dummy.c")
	mainSrc := filepath.Join(dir, "main.c")
	fakeLib := filepath.Join(dir, "libmissing_d1_test.so.1")
	server := filepath.Join(dir, "llama-server")
	if err := os.WriteFile(libSrc, []byte("int d1_sym(void) { return 42; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainSrc, []byte("extern int d1_sym(void); int main(void) { return d1_sym(); }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(cc, "-shared", "-fPIC", "-Wl,-soname,libmissing_d1_test.so.1", "-o", fakeLib, libSrc).CombinedOutput(); err != nil {
		t.Fatalf("compile fake lib: %v\n%s", err, out)
	}
	if out, err := exec.Command(cc, "-o", server, mainSrc, fakeLib).CombinedOutput(); err != nil {
		t.Fatalf("compile server: %v\n%s", err, out)
	}
	// Remove the temporary library so DT_NEEDED libmissing_d1_test.so.1 is missing from both server dir and system paths.
	if err := os.Remove(fakeLib); err != nil {
		t.Fatal(err)
	}
	missing := MissingLibraries(dir, nil)
	if !slices.Contains(missing, "libmissing_d1_test.so.1") {
		t.Fatalf("MissingLibraries(ELF) = %v, want libmissing_d1_test.so.1", missing)
	}
}
