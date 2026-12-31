package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProofRejectsIndirectFoldersAndShards(t *testing.T) {
	spec, p := testSpec(t)
	link := filepath.Join(spec.Llama, "external")
	if err := os.Symlink(p.Home, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Fingerprint(spec, nil); err == nil {
		t.Error("accepted folder link")
	}
	os.Remove(link)
	second := filepath.Join(filepath.Dir(spec.Model), "m-00002-of-00002.gguf")
	os.Remove(second)
	if err := os.Symlink(spec.Model, second); err != nil {
		t.Fatal(err)
	}
	if _, err := spec.ModelFiles(); err == nil {
		t.Error("accepted indirect shard")
	}
}
func TestSeatbeltModelMappingAndLimits(t *testing.T) {
	s, _ := testSpec(t)
	args := seatbeltFlags(s, []string{s.Model}, s.Server())
	if strings.Contains(args[len(args)-1], `file-map-executable (subpath (param "READ`) {
		t.Error("executable model")
	}
	if !strings.Contains(args[1], "ulimit -n") {
		t.Error("no descriptor limit")
	}
}
