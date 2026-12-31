package worker

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// A container can share /proc/meminfo with its host. Account for each
// visible memory controller, including limits on a parent slice.
func availableGiB(host int, membership, root string) int {
	for line := range strings.Lines(membership) {
		fields := strings.SplitN(strings.TrimSpace(line), ":", 3)
		if len(fields) != 3 || !filepath.IsAbs(fields[2]) {
			continue
		}
		base, limit, usage := root, "memory.max", "memory.current"
		if fields[1] == "" {
			if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); os.IsNotExist(err) {
				if info, err := os.Stat(filepath.Join(root, "unified")); err == nil && info.IsDir() {
					base = filepath.Join(root, "unified")
				}
			}
		}
		if fields[1] != "" {
			if !slices.Contains(strings.Split(fields[1], ","), "memory") {
				continue
			}
			base, limit, usage = filepath.Join(root, "memory"), "memory.limit_in_bytes", "memory.usage_in_bytes"
		}
		for dir := filepath.Join(base, filepath.Clean(fields[2])); ; dir = filepath.Dir(dir) {
			if maximum, ok := byteCount(filepath.Join(dir, limit)); ok {
				if used, ok := byteCount(filepath.Join(dir, usage)); ok {
					used -= min(used, reclaimable(dir, fields[1] != ""))
					host = min(host, int(max(0, maximum-used)/bytesPerGiB))
				}
			}
			if dir == base {
				break
			}
		}
	}
	return host
}

func byteCount(path string) (int64, bool) {
	value, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(value)), 10, 64)
	return n, err == nil && n >= 0
}

func reclaimable(dir string, v1 bool) int64 {
	key := "inactive_file"
	if v1 {
		key = "total_inactive_file"
	}
	data, _ := os.ReadFile(filepath.Join(dir, "memory.stat"))
	for row := range strings.Lines(string(data)) {
		cols := strings.Fields(row)
		if len(cols) == 2 && cols[0] == key {
			n, err := strconv.ParseInt(cols[1], 10, 64)
			if err == nil && n > 0 {
				return n
			}
			break
		}
	}
	return 0
}
