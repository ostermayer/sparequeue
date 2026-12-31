package tray

import (
	"fmt"

	"github.com/ostermayer/sparequeue/internal/config"
)

// HistoryView carries history settings and summary shown in the tray History submenu.
type HistoryView struct {
	Enabled         bool
	IsHub           bool
	Settings        config.History
	Count           int
	Unseen          int
	Bytes           int64
	OverLimitUnseen int
	Err             string
}

func historyItems(h HistoryView) []Item {
	var items []Item
	if h.Err != "" {
		items = append(items, line("Error: "+h.Err))
	} else {
		items = append(items, line("Used · "+config.FormatBytes(h.Bytes)))
		if h.IsHub {
			unit := "jobs"
			if h.Count == 1 {
				unit = "job"
			}
			items = append(items, line(fmt.Sprintf("Ended · %d %s (%d unopened)", h.Count, unit, h.Unseen)))
			if h.OverLimitUnseen > 0 {
				items = append(items, line(fmt.Sprintf("Over the limit: %d new results are kept until you open them or for 24 hours.", h.OverLimitUnseen)))
			}
		} else {
			unit := "entries"
			if h.Count == 1 {
				unit = "entry"
			}
			items = append(items, line(fmt.Sprintf("Entries · %d local %s", h.Count, unit)))
		}
	}

	effKeep := h.Settings.EffectiveKeepDays()
	var keepOpts []Item
	for _, opt := range []struct {
		label, value string
		days         int
	}{
		{"1 day", "1d", 1},
		{"7 days", "7d", 7},
		{"30 days", "30d", 30},
		{"Until I clear it", "forever", config.HistoryForever},
	} {
		keepOpts = append(keepOpts, choice(opt.label, "history_keep", opt.value, h.Err == "" && effKeep == opt.days))
	}

	effLimit := h.Settings.EffectiveLimitBytes()
	var limitOpts []Item
	for _, opt := range []struct {
		label, value string
		bytes        int64
	}{
		{"500 MB", "500MB", 500_000_000},
		{"1 GB", "1GB", 1_000_000_000},
		{"5 GB", "5GB", 5_000_000_000},
		{"20 GB", "20GB", 20_000_000_000},
		{"Off", "off", config.HistoryLimitOff},
	} {
		limitOpts = append(limitOpts, choice(opt.label, "history_limit", opt.value, h.Err == "" && effLimit == opt.bytes))
	}

	items = append(items,
		group("Keep", keepOpts),
		group("Limit", limitOpts),
	)
	if h.Err == "" {
		items = append(items, button("Clear Now", "history_clear", ""))
	}
	return items
}
