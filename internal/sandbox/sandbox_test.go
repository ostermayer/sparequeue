package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The test binary is its own probe.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		os.Exit(Probe(os.Args[2:]))
	}
	os.Exit(m.Run())
}

func testSpec(t *testing.T) (Spec, Places) {
	t.Helper()
	base, err := os.MkdirTemp("", "s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if base, err = filepath.EvalSymlinks(base); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"home", "state", "run", "run/socket", "run/scratch", "llama", "models"} {
		if err := os.Mkdir(filepath.Join(base, folder), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"run/key", "llama/llama-server", "models/m-00001-of-00002.gguf", "models/m-00002-of-00002.gguf", "models/m-00001-of-00003.gguf"} {
		if err := os.WriteFile(filepath.Join(base, file), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	at := func(name string) string { return filepath.Join(base, name) }
	spec := Spec{
		Llama: at("llama"), Model: at("models/m-00001-of-00002.gguf"), Key: at("run/key"),
		Socket: at("run/socket/llama.sock"), Scratch: at("run/scratch"),
	}
	return spec, Places{Spec: spec, Home: at("home"), State: at("state"), Run: at("run")}
}

func needSandbox(t *testing.T) {
	t.Helper()
	for _, program := range []string{"bwrap", "/usr/bin/sandbox-exec"} {
		if _, err := exec.LookPath(program); err == nil {
			return
		}
	}
	if os.Getenv("SPAREQUEUE_NEED_SANDBOX") != "" {
		t.Fatal("no sandbox program")
	}
	t.Skip("no sandbox program")
}

func TestTheRealSandboxBlocksEveryProbe(t *testing.T) {
	needSandbox(t)
	_, places := testSpec(t)
	count := 0
	err := Test(t.Context(), places, func(check Check) {
		count++
		t.Logf("%v %s", check.Passed, check.What)
	})
	if err != nil || count < 15 {
		t.Errorf("%d checks, %v", count, err)
	}
	for _, folder := range []string{places.Home, places.State} {
		if entries, _ := os.ReadDir(folder); len(entries) != 0 {
			t.Errorf("%s holds %v", folder, entries)
		}
	}
}

// A test that can't fail proves nothing. So here the sandbox shows too much, or the probe is broken.
func TestTheTestFindsAHole(t *testing.T) {
	needSandbox(t)
	spec, places := testSpec(t)
	places.Spec.Extra = []string{places.Home}
	var failed []string
	collect := func(check Check) {
		if !check.Passed {
			failed = append(failed, check.What)
		}
	}
	if err := Test(t.Context(), places, collect); err == nil || len(failed) != 1 || !strings.Contains(failed[0], "home folder: ALLOWED") {
		t.Errorf("%v, %q", err, failed)
	}
	failed = nil
	own, _ := os.Executable()
	tester := tester{ctx: t.Context(), spec: spec, own: own, report: collect}
	tester.mustBeBlocked(probe{"a missing file", "read", "/does/not/exist"})
	if len(failed) != 1 || !strings.Contains(failed[0], "proves nothing") {
		t.Errorf("%q", failed)
	}
}

func TestAllPartsOfAModelAreVisible(t *testing.T) {
	spec, _ := testSpec(t)
	parts, err := spec.ModelFiles()
	if err != nil || len(parts) != 2 {
		t.Errorf("%v, %v", parts, err)
	}
	spec.Model = "/one.gguf"
	if parts, _ := spec.ModelFiles(); !slices.Equal(parts, []string{"/one.gguf"}) {
		t.Errorf("%v", parts)
	}
}

func TestThePathsNeverBecomeRulesOfTheProfile(t *testing.T) {
	spec, _ := testSpec(t)
	spec.Scratch = `/x")) (allow default) ((`
	hostile := `/models/a")) (allow network*) ((`
	flags := seatbeltFlags(spec, []string{hostile}, "/llama/llama-server")
	rules := flags[len(flags)-1]
	if strings.Contains(rules, "allow default") || strings.Contains(rules, "network*") {
		t.Error("a path became a rule")
	}
	if !slices.Contains(flags, "READ0="+hostile) || !strings.HasSuffix(rules, "(allow file-read* (subpath (param \"READ0\")))\n") {
		t.Errorf("%q", flags)
	}
	if strings.Contains(rules, "network-outbound (") || strings.Contains(rules, "(allow process-fork") {
		t.Error("the profile allows too much")
	}
}

func TestTheProofIsForExactlyThisVersion(t *testing.T) {
	needSandbox(t)
	spec, places := testSpec(t)
	proof := filepath.Join(places.State, "tested")
	first, err := Fingerprint(spec, []string{"-c", "1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckProof(proof, first); !errors.Is(err, ErrNotTested) {
		t.Errorf("without a test: %v", err)
	}
	if err := errors.Join(SaveProof(proof, first), CheckProof(proof, first)); err != nil {
		t.Fatal(err)
	}
	library := filepath.Join(spec.Llama, "lib.so")
	// The changes run in any order, and a link without its target is an error of its own.
	if err := os.WriteFile(library, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(){
		"a library":           func() { _ = os.WriteFile(library, []byte("1"), 0o600) },
		"the same size":       func() { _ = os.WriteFile(library, []byte("2"), 0o600) },
		"a link":              func() { _ = os.Symlink("lib.so", filepath.Join(spec.Llama, "lib.so.1")) },
		"the model":           func() { _ = os.WriteFile(spec.Model, []byte("other"), 0o600) },
		"what else it shares": func() { spec.Extra = []string{places.Home} },
	} {
		before, _ := Fingerprint(spec, nil)
		change()
		if after, err := Fingerprint(spec, nil); err != nil || after == before {
			t.Errorf("%s changed, but the fingerprint did not (%v)", name, err)
		}
	}
	if other, _ := Fingerprint(spec, []string{"-c", "2"}); CheckProof(proof, other) == nil {
		t.Error("other arguments were accepted")
	}
}
