package tray

import (
	"strings"
	"testing"

	"github.com/ostermayer/sparequeue/internal/setup"
	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestTraySetupMenuItems(t *testing.T) {
	// Active setup shows progress and Cancel Setup button, even on an inactive worker.
	items := menu(View{
		Local:          &worker.Status{Phase: "inactive", Setup: &setup.Progress{Active: true, Phase: "llama", Detail: "llama.cpp", Done: 10 << 20, Total: 20 << 20}},
		InstallLlamaMB: 31,
	})
	joined := strings.Join(itemLabels(items), "\n")
	if !strings.Contains(joined, "llama.cpp:") || !strings.Contains(joined, "Cancel Setup") {
		t.Fatalf("expected active setup + cancel items:\n%s", joined)
	}
	if strings.Contains(joined, "Install llama.cpp") {
		t.Fatalf("should not show Install llama.cpp while setup is active:\n%s", joined)
	}

	// Inactive with missing llama.cpp and Bubblewrap shows Install button and read-only terminal command.
	items2 := menu(View{
		Local:          &worker.Status{Phase: "inactive", Missing: []string{"Install llama.cpp with sq setup."}},
		InstallLlamaMB: 31,
		SetupCommand:   "sudo apt install bubblewrap",
	})
	joined2 := strings.Join(itemLabels(items2), "\n")
	if !strings.Contains(joined2, "Install llama.cpp (31 MB)") || !strings.Contains(joined2, "Run in terminal: sudo apt install bubblewrap") {
		t.Fatalf("expected install button and terminal command:\n%s", joined2)
	}
}

func itemLabels(items []Item) []string {
	var out []string
	for _, it := range items {
		if it.Label != "" {
			out = append(out, it.Label)
		}
		out = append(out, itemLabels(it.Children)...)
	}
	return out
}
