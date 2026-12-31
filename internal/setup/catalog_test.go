package setup

import (
	"strings"
	"testing"
)

func TestSources(t *testing.T) {
	for _, raw := range []string{"org/repo", "org/repo:Q4_K_M", "https://huggingface.co/org/repo", "github:org/repo", "https://github.com/org/repo/releases/tag/v2"} {
		v, err := ParseSource(raw)
		if err != nil || v.ID != "org/repo" {
			t.Fatal(raw, v, err)
		}
	}
	for _, tc := range []struct {
		raw, file string
	}{
		{"https://huggingface.co/org/repo/blob/main/demo-Q4_K_M.gguf", "demo-Q4_K_M.gguf"},
		{"https://huggingface.co/org/repo/resolve/main/sub/demo-Q4_K_M.gguf", "sub/demo-Q4_K_M.gguf"},
		{"https://github.com/org/repo/releases/download/v2/demo-Q4_K_M.gguf", "demo-Q4_K_M.gguf"},
	} {
		v, err := ParseSource(tc.raw)
		if err != nil || v.ID != "org/repo" || v.File != tc.file {
			t.Fatalf("ParseSource(%q) = %+v, %v", tc.raw, v, err)
		}
	}
	for _, raw := range []string{"a/..", "a/../x", "http://github.com/a/b", "https://github.com.bad/x/y", "https://x@github.com/x/y", "a/b?token=secret", "a/b:x/sp", "a/\n", "https://huggingface.co/org/repo/blob/main/weights.safetensors"} {
		if _, err := ParseSource(raw); err == nil {
			t.Fatal(raw)
		}
	}
}
func TestModels(t *testing.T) {
	list := []asset{{"bad/../evil.gguf", 1, "", ""}, {"a.bin", 1, "", ""}, {"a-Q4_K_M-00001-of-00002.gguf", 20, "", ""}, {"a-Q4_K_M-00002-of-00002.gguf", 10, "", ""}, {"a-Q8_0.gguf", 90, "", ""}, {"a-Q3_K-00002-of-00002.gguf", 2, "", ""}, {"a.safetensors", 1, "", ""}}
	c := Catalog{Source: Source{ID: "org/repo"}}
	c.collect(list, Budget{RAM: 40})
	if len(c.Models) != 2 || c.Default < 0 || c.Models[c.Default].Size != 30 || len(c.Models[c.Default].Files) != 2 {
		t.Fatal(c.Models, c.Default)
	}
}
func TestDefaultQuantAndVRAMBudget(t *testing.T) {
	list := []asset{
		{"m-F16.gguf", 100, "", ""},
		{"m-BF16.gguf", 100, "", ""},
		{"m-Q8_0.gguf", 60, "", ""},
		{"m-Q4_K_M.gguf", 30, "", ""},
	}
	// Plenty of RAM and no discrete VRAM: prefer Q8_0 over F16/BF16.
	c := Catalog{Source: Source{ID: "org/repo"}}
	c.collect(list, Budget{RAM: 200})
	if c.Default < 0 || c.Models[c.Default].Quant != "Q8_0" {
		t.Fatalf("expected Q8_0 over F16/BF16, got default=%d models=%+v", c.Default, c.Models)
	}
	// Discrete VRAM fits Q4_K_M (30), RAM fits Q8_0 (60): default is Q4_K_M; Q8_0 is fits+slow.
	c2 := Catalog{Source: Source{ID: "org/repo"}}
	c2.collect(list, Budget{VRAM: 40, RAM: 80})
	if c2.Default < 0 || c2.Models[c2.Default].Quant != "Q4_K_M" || c2.Models[c2.Default].Slow {
		t.Fatalf("expected Q4_K_M in VRAM, got default=%d models=%+v", c2.Default, c2.Models)
	}
	var q8 Model
	for _, m := range c2.Models {
		if m.Quant == "Q8_0" {
			q8 = m
		}
	}
	if !q8.Fits || !q8.Slow {
		t.Fatalf("expected Q8_0 to be fits+slow, got %+v", q8)
	}
	// F16 only chosen when nothing <= Q8 exists.
	c3 := Catalog{Source: Source{ID: "org/repo"}}
	c3.collect([]asset{{"m-F16.gguf", 50, "", ""}}, Budget{RAM: 100})
	if c3.Default != 0 || c3.Models[0].Quant != "F16" {
		t.Fatalf("expected F16 fallback when only option, got %+v", c3)
	}
	// Direct file URL selects that exact file.
	c4 := Catalog{Source: Source{ID: "org/repo", File: "m-F16.gguf"}}
	c4.collect(list, Budget{RAM: 200})
	if len(c4.Models) != 1 || c4.Default != 0 || c4.Models[0].Name != "m-F16.gguf" {
		t.Fatalf("expected direct file selection, got %+v", c4)
	}
}
func TestSystems(t *testing.T) {
	for d, want := range map[string]string{"arch": "pacman", "debian": "apt", "fedora": "dnf", "opensuse": "zypper", "alpine": "apk", "nixos": "nix"} {
		cmd := Package(d, "bubblewrap")
		if !strings.Contains(strings.Join(cmd, " "), want) {
			t.Fatal(d, cmd)
		}
	}
	if Compatible("alpine", "musl") || Compatible("nixos", "2.44") || Compatible("debian", "2.27") || !Compatible("arch", "2.42") {
		t.Fatal("system detection")
	}
}
