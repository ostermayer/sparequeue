package tray

import (
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestTrayDuplicateModelNamesUsePathAndPlace(t *testing.T) {
	items := models(&worker.Status{
		Models: []worker.Model{
			{Name: "foo", Path: "/a/foo.gguf", Place: "LM Studio (~/a)", Fits: true},
			{Name: "foo", Path: "/b/foo.gguf", Place: "Hugging Face (~/b)", Fits: true},
		},
	})
	if len(items) != 2 {
		t.Fatalf("len(items)=%d, want 2", len(items))
	}
	if items[0].Value != "/a/foo.gguf" || items[1].Value != "/b/foo.gguf" {
		t.Fatalf("tray model values=%q, %q; want full paths", items[0].Value, items[1].Value)
	}
	if !strings.Contains(items[0].Label, "LM Studio") || !strings.Contains(items[1].Label, "Hugging Face") {
		t.Fatalf("tray model labels missing Place: %q, %q", items[0].Label, items[1].Label)
	}
}

func TestTrayShowsInstallLlamaBeforeSelectModelAndFirstOffer(t *testing.T) {
	// Early return 1: Select Model (unselected models exist + InstallLlamaMB > 0).
	items1 := menu(View{
		Local: &worker.Status{
			Phase:  "inactive",
			Models: []worker.Model{{Name: "demo.gguf", Fits: true}},
		},
		InstallLlamaMB: 31,
	})
	joined1 := strings.Join(itemLabels(items1), "\n")
	if !strings.Contains(joined1, "Install llama.cpp (31 MB)") || !strings.Contains(joined1, "Select Model") {
		t.Fatalf("Select Model view missing Install llama.cpp:\n%s", joined1)
	}

	// Early return 2: FirstOffer + InstallLlamaMB > 0.
	items2 := menu(View{
		Local:          &worker.Status{Phase: "inactive"},
		FirstOffer:     true,
		InstallLlamaMB: 31,
	})
	joined2 := strings.Join(itemLabels(items2), "\n")
	if !strings.Contains(joined2, "Install llama.cpp (31 MB)") || !strings.Contains(joined2, "Available") {
		t.Fatalf("FirstOffer view missing Install llama.cpp:\n%s", joined2)
	}
}
