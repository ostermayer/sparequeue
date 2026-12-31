package worker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/setup"
)

func TestFoundServerRemembersFoundFlagAndRestrictsSpec(t *testing.T) {
	base := t.TempDir()
	stateDir := filepath.Join(base, "state")
	runDir := filepath.Join(base, "run")
	foundDir := filepath.Join(base, "found-llama")
	customDir := filepath.Join(base, "custom-llama")
	managedDir := setup.Installed(stateDir)
	for _, d := range []string{stateDir, runDir, foundDir, customDir, managedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{foundDir, customDir, managedDir} {
		if err := os.WriteFile(filepath.Join(d, "llama-server"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	modelPath := filepath.Join(base, "m.gguf")
	if err := os.WriteFile(modelPath, []byte("GGUF"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Auto-discovered on PATH: LlamaSingleFiles == true.
	t.Setenv("PATH", foundDir)
	wFound := Worker{
		Paths:  config.Paths{State: stateDir, Run: runDir},
		Config: config.Worker{LlamaFolder: filepath.Join(stateDir, "llama"), Model: modelPath},
	}
	specFound, err := wFound.spec()
	if err != nil || !specFound.LlamaSingleFiles {
		t.Fatalf("auto-discovered server spec: single=%t err=%v", specFound.LlamaSingleFiles, err)
	}

	// Saved with LlamaFolderFound=true: still LlamaSingleFiles == true.
	wSavedFound := Worker{
		Paths:  config.Paths{State: stateDir, Run: runDir},
		Config: config.Worker{LlamaFolder: foundDir, LlamaFolderFound: true, Model: modelPath},
	}
	specSaved, err := wSavedFound.spec()
	if err != nil || !specSaved.LlamaSingleFiles {
		t.Fatalf("saved found server spec: single=%t err=%v", specSaved.LlamaSingleFiles, err)
	}

	// User-set custom LlamaFolder (LlamaFolderFound=false): whole folder allowed.
	wCustom := Worker{
		Paths:  config.Paths{State: stateDir, Run: runDir},
		Config: config.Worker{LlamaFolder: customDir, Model: modelPath},
	}
	specCustom, err := wCustom.spec()
	if err != nil || specCustom.LlamaSingleFiles {
		t.Fatalf("custom server spec: single=%t err=%v", specCustom.LlamaSingleFiles, err)
	}

	// Managed build: whole folder allowed.
	wManaged := Worker{
		Paths:  config.Paths{State: stateDir, Run: runDir},
		Config: config.Worker{LlamaFolder: managedDir, Model: modelPath},
	}
	specManaged, err := wManaged.spec()
	if err != nil || specManaged.LlamaSingleFiles {
		t.Fatalf("managed server spec: single=%t err=%v", specManaged.LlamaSingleFiles, err)
	}
}
