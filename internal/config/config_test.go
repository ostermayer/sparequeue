package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const good = `{"hub": {"workers": [{"name": "worker-1", "slots": 2}, {"name": "hub"}], "limits": {"steps": 7}},
 "worker": {"name": "hub", "llama_folder": "/opt/llama", "model": "/srv/m.gguf"}}`

func TestParseFillsInDefaults(t *testing.T) {
	config, err := Parse([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if config.Hub.Limits.Steps != 7 || config.Hub.Limits.Repeats != DefaultLimits.Repeats {
		t.Errorf("limits %+v", config.Hub.Limits)
	}
	if config.Hub.Workers[0].Slots != 2 || config.Hub.Workers[1].Slots != 1 || config.Worker.Context != defaultContext {
		t.Errorf("config %+v %+v", config.Hub, config.Worker)
	}
}

func TestParseRefuses(t *testing.T) {
	worker := func(fields string) string {
		return `{"worker": {"name": "worker-1", "hub": "hub", "llama_folder": "/l", "model": "/m"` + fields + `}}`
	}
	for name, text := range map[string]string{
		"nothing":            `{}`,
		"unknown field":      `{"hub": {"limits": {"step": 5}}}`,
		"text after the end": `{"hub": {}} {}`,
		"negative limit":     `{"hub": {"limits": {"steps": -1}}}`,
		"wrong name":         `{"hub": {"workers": [{"name": "../x"}]}}`,
		"name twice":         `{"hub": {"workers": [{"name": "a"}, {"name": "a"}]}}`,
		"relative path":      worker(`, "extra_read_only": ["lib"]`),
		"unlisted local":     `{"hub": {}, "worker": {"name": "a", "llama_folder": "/l", "model": "/m"}}`,
		"option for ssh":     strings.Replace(worker(""), `"hub": "hub"`, `"hub": "-oProxyCommand=x"`, 1),
	} {
		if _, err := Parse([]byte(text)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := Parse([]byte(worker(""))); err != nil {
		t.Errorf("a good worker was refused: %v", err)
	}
}

func TestLoadRefusesAFileThatOthersCanChange(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	_ = os.WriteFile(path, []byte(good), 0o600)
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(path, 0o666)
	if _, err := Load(path); err == nil {
		t.Error("the file was accepted")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(good))
	f.Add([]byte(`{"worker": {"slots": 1e99}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		config, err := Parse(data)
		if err == nil && config.Hub != nil && config.Hub.Limits.Steps <= 0 {
			t.Error("a limit is off")
		}
	})
}
