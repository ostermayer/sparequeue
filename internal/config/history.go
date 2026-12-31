package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	DefaultHistoryDays        = 7
	DefaultHistoryBytes int64 = 5_000_000_000 // 5 GB
	HistoryForever            = -1
	HistoryLimitOff           = -1
	maxHistoryDays            = 36500
	maxHistoryBytes     int64 = 1 << 50
)

// History controls rolling retention of ended jobs.
// Zero values use defaults (7 days, 5 GB). -1 disables that limit (forever / off).
type History struct {
	KeepDays   int   `json:"keep_days,omitempty"`
	LimitBytes int64 `json:"limit_bytes,omitempty"`
}

// EffectiveKeepDays returns the active retention in days, or HistoryForever (-1).
func (h History) EffectiveKeepDays() int {
	if h.KeepDays == 0 {
		return DefaultHistoryDays
	}
	return h.KeepDays
}

// EffectiveLimitBytes returns the active size limit in bytes, or HistoryLimitOff (-1).
func (h History) EffectiveLimitBytes() int64 {
	if h.LimitBytes == 0 {
		return DefaultHistoryBytes
	}
	return h.LimitBytes
}

// Check validates configured history limits.
func (h History) Check() error {
	if h.KeepDays < HistoryForever || h.KeepDays > maxHistoryDays {
		return fmt.Errorf("history keep_days must be -1, 0, or 1 to %d", maxHistoryDays)
	}
	if h.LimitBytes < HistoryLimitOff || h.LimitBytes > maxHistoryBytes {
		return errors.New("history limit_bytes is out of range")
	}
	return nil
}

// ParseHistoryKeep parses values such as "1d", "7d", "30d", or "forever".
func ParseHistoryKeep(text string) (int, error) {
	s := strings.ToLower(strings.TrimSpace(text))
	if s == "forever" {
		return HistoryForever, nil
	}
	num, ok := strings.CutSuffix(s, "d")
	if !ok || num == "" {
		return 0, errors.New("use a number of days such as 1d, 7d, 30d, or forever")
	}
	days, err := strconv.Atoi(num)
	if err != nil || days < 1 || days > maxHistoryDays {
		return 0, fmt.Errorf("keep days must be between 1d and %dd, or forever", maxHistoryDays)
	}
	return days, nil
}

// FormatHistoryKeep renders a keep setting for humans.
func FormatHistoryKeep(days int) string {
	if days == 0 {
		days = DefaultHistoryDays
	}
	if days < 0 {
		return "forever"
	}
	return fmt.Sprintf("%dd", days)
}

// ParseHistoryLimit parses values such as "5GB", "500MB", "10GiB", or "off".
func ParseHistoryLimit(text string) (int64, error) {
	s := strings.TrimSpace(text)
	if strings.EqualFold(s, "off") {
		return HistoryLimitOff, nil
	}
	upper := strings.ToUpper(strings.ReplaceAll(s, " ", ""))
	units := []struct {
		suffix string
		mult   int64
	}{
		{"TIB", 1 << 40}, {"GIB", 1 << 30}, {"MIB", 1 << 20}, {"KIB", 1 << 10},
		{"TB", 1_000_000_000_000}, {"GB", 1_000_000_000}, {"MB", 1_000_000}, {"KB", 1_000},
		{"B", 1},
	}
	for _, u := range units {
		if numStr, ok := strings.CutSuffix(upper, u.suffix); ok && numStr != "" {
			n, err := strconv.ParseInt(numStr, 10, 64)
			if err != nil || n < 1 || n > maxHistoryBytes/u.mult {
				return 0, errors.New("use a positive size such as 500MB, 5GB, or off")
			}
			return n * u.mult, nil
		}
	}
	return 0, errors.New("use a size with a unit such as 500MB, 5GB, or off")
}

// FormatHistoryLimit renders a byte limit for humans.
func FormatHistoryLimit(bytes int64) string {
	if bytes == 0 {
		bytes = DefaultHistoryBytes
	}
	if bytes < 0 {
		return "off"
	}
	return FormatBytes(bytes)
}

// FormatBytes formats a non-negative byte count in compact decimal units.
func FormatBytes(bytes int64) string {
	switch {
	case bytes >= 1_000_000_000:
		if bytes%1_000_000_000 == 0 {
			return fmt.Sprintf("%d GB", bytes/1_000_000_000)
		}
		return fmt.Sprintf("%.1f GB", float64(bytes)/1_000_000_000)
	case bytes >= 1_000_000:
		if bytes%1_000_000 == 0 {
			return fmt.Sprintf("%d MB", bytes/1_000_000)
		}
		return fmt.Sprintf("%.1f MB", float64(bytes)/1_000_000)
	case bytes >= 1_000:
		return fmt.Sprintf("%d KB", bytes/1_000)
	default:
		return fmt.Sprintf("%d B", max(bytes, 0))
	}
}
