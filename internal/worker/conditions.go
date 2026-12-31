package worker

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The parsers build on every system, so that each can be tested on every system.

const bytesPerGiB = 1 << 30

var errNoMemoryFacts = errors.New("the system does not say how much memory is free")

// parseMeminfo reads /proc/meminfo of Linux.
func parseMeminfo(content string) (int, error) {
	for line := range strings.Lines(content) {
		if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "MemAvailable:" {
			kib, err := strconv.Atoi(fields[1])
			return kib / (1024 * 1024), err
		}
	}
	return 0, errNoMemoryFacts
}

// parseVMStat reads the output of vm_stat of macOS. It adds what the system can use at once: free pages, files in the
// cache and purgeable memory. "Inactive" would be wrong, because it has memory of programs in it.
func parseVMStat(content string) (int, error) {
	pages, pageSize := 0, 0
	for line := range strings.Lines(content) {
		if _, after, found := strings.Cut(line, "page size of "); found {
			number, _, _ := strings.Cut(after, " ")
			pageSize, _ = strconv.Atoi(number)
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		switch name {
		case "Pages free", "Pages purgeable", "File-backed pages":
			count, err := strconv.Atoi(strings.TrimSuffix(strings.TrimSpace(value), "."))
			if err != nil {
				return 0, err
			}
			pages += count
		}
	}
	if pages == 0 || pageSize == 0 {
		return 0, errNoMemoryFacts
	}
	return pages * pageSize / bytesPerGiB, nil
}

var capacity = regexp.MustCompile(`([0-9]{1,3})%`)

func macSupply(content string, known bool) Supply {
	s := Supply{HasBattery: known || strings.Contains(content, "InternalBattery") || strings.Contains(content, "'Battery Power'"), Percent: -1}
	s.OnBattery = s.HasBattery && !strings.Contains(content, "'AC Power'")
	for line := range strings.Lines(content) {
		if !strings.Contains(line, "InternalBattery") {
			continue
		}
		if m := capacity.FindStringSubmatch(line); m != nil {
			s.Percent = percent(m[1])
		}
		break
	}
	return s
}

func percent(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > 100 {
		return -1
	}
	return n
}

func linuxSupply(folder string, known bool) Supply {
	read := func(supply, name string) string {
		data, _ := os.ReadFile(filepath.Join(folder, supply, name))
		return strings.TrimSpace(string(data))
	}
	s := Supply{Percent: -1}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return Supply{known, known, -1}
	}
	online, charging := false, true
	for _, entry := range entries {
		name := entry.Name()
		if read(name, "scope") == "Device" || read(name, "present") == "0" {
			continue
		}
		typ := read(name, "type")
		if typ != "Battery" && !(typ == "" && strings.HasPrefix(name, "BAT")) {
			online = online || read(name, "online") == "1"
			continue
		}
		n := percent(read(name, "capacity"))
		if !s.HasBattery || n < s.Percent {
			s.Percent = n
		}
		s.HasBattery = true
		status := read(name, "status")
		charging = charging && (status == "Charging" || status == "Full")
	}
	if known && !s.HasBattery {
		return Supply{true, !online, -1}
	}
	s.OnBattery = s.HasBattery && !online && !charging
	return s
}
