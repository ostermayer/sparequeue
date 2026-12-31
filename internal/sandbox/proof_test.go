package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestProofTracksContentsEvenWithTheSameTimestamp(t *testing.T) {
	needSandbox(t)
	spec, places := testSpec(t)
	extra := filepath.Join(places.Home, "library")
	if err := os.WriteFile(extra, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	spec.Extra = []string{places.Home}
	parts, err := spec.ModelFiles()
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		t.Helper()
		sum, err := Fingerprint(spec, nil)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	for _, path := range append(parts, extra) {
		before := fingerprint()
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(os.WriteFile(path, []byte("y"), 0600), os.Chtimes(path, info.ModTime(), info.ModTime())); err != nil {
			t.Fatal(err)
		}
		if before == fingerprint() {
			t.Errorf("unchanged proof for %s", path)
		}
	}
	before := fingerprint()
	spec.Scratch += "2"
	if before == fingerprint() {
		t.Error("scratch path not covered")
	}
	proof := filepath.Join(places.State, "tested")
	if err := SaveProof(proof, ""); err != nil {
		t.Fatal(err)
	}
	if CheckProof(proof, "") == nil {
		t.Error("accepted an invalidated proof")
	}
}

func TestProbeLeavesExistingFilesAlone(t *testing.T) {
	_, places := testSpec(t)
	old := filepath.Join(places.Home, ".sparequeue-canary")
	if err := os.WriteFile(old, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	stop, err := places.prepare()
	stop()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAndRemove(old); err == nil {
		t.Fatal("reused a file")
	}
	if data, err := os.ReadFile(old); err != nil || string(data) != "keep" {
		t.Fatalf("lost old contents %v", err)
	}
}
