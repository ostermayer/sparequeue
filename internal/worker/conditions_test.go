package worker

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFreeMemory(t *testing.T) {
	if got, err := parseMeminfo("MemTotal: 99999999 kB\nMemAvailable:   67108864 kB\n"); got != 64 || err != nil {
		t.Errorf("Linux: %d, %v", got, err)
	}
	macOS := `Mach Virtual Memory Statistics: (page size of 16384 bytes)
Pages free:                              65536.
Pages active:                          9000000.
Pages inactive:                        9000000.
Pages purgeable:                         65536.
File-backed pages:                      131072.
`
	if got, err := parseVMStat(macOS); got != 4 || err != nil {
		t.Errorf("macOS: %d, %v", got, err)
	}
	if _, err := parseVMStat("nothing"); err == nil {
		t.Error("no error without facts")
	}
}

func TestPower(t *testing.T) {
	if !macSupply("Now drawing from 'Battery Power'\n", false).OnBattery || macSupply("Now drawing from 'AC Power'\n", false).OnBattery {
		t.Error("macOS")
	}
	for name, test := range map[string]struct {
		files map[string]string
		want  bool
	}{
		"no battery": {nil, false},
		"battery":    {map[string]string{"BAT0/type": "Battery", "BAT0/status": "Discharging", "AC/type": "Mains", "AC/online": "0"}, true},
		"plugged in": {map[string]string{"BAT0/type": "Battery", "BAT0/status": "Discharging", "AC/type": "Mains", "AC/online": "1"}, false},
		"mouse":      {map[string]string{"m/type": "Battery", "m/status": "Discharging", "m/scope": "Device"}, false},
	} {
		folder := t.TempDir()
		for file, content := range test.files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(folder, file)), 0o700)
			_ = os.WriteFile(filepath.Join(folder, file), []byte(content+"\n"), 0o600)
		}
		if got := linuxSupply(folder, false).OnBattery; got != test.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestUnknownBattery(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "BAT"), 0700)
	os.WriteFile(filepath.Join(dir, "BAT/type"), []byte("Battery"), 0600)
	if !linuxSupply(dir, false).OnBattery {
		t.Fatal("assumed mains without status")
	}
}

func TestLostPowerFacts(t *testing.T) {
	if s := linuxSupply(t.TempDir(), true); !s.OnBattery {
		t.Error("lost system battery assumed AC")
	}
	if s := macSupply("", true); !s.OnBattery || s.Percent != -1 {
		t.Error("failed query assumed AC")
	}
	if s := macSupply("", false); s.OnBattery {
		t.Error("desktop has no battery")
	}
}
