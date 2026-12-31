package config

import "testing"

func TestHistoryDefaultsParseAndFormat(t *testing.T) {
	var def History
	if def.EffectiveKeepDays() != 7 || def.EffectiveLimitBytes() != 5_000_000_000 {
		t.Fatalf("defaults=%d/%d", def.EffectiveKeepDays(), def.EffectiveLimitBytes())
	}
	if err := def.Check(); err != nil {
		t.Fatal(err)
	}
	if err := (History{KeepDays: -2}).Check(); err == nil {
		t.Fatal("expected error for keep_days=-2")
	}
	if err := (History{LimitBytes: -2}).Check(); err == nil {
		t.Fatal("expected error for limit_bytes=-2")
	}

	for input, want := range map[string]int{"1d": 1, "7d": 7, "30d": 30, "forever": HistoryForever, " FOREVER ": HistoryForever} {
		got, err := ParseHistoryKeep(input)
		if err != nil || got != want {
			t.Fatalf("ParseHistoryKeep(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "0d", "-1d", "7w", "7", "99999d"} {
		if _, err := ParseHistoryKeep(bad); err == nil {
			t.Errorf("ParseHistoryKeep(%q) should fail", bad)
		}
	}
	if FormatHistoryKeep(0) != "7d" || FormatHistoryKeep(HistoryForever) != "forever" || FormatHistoryKeep(30) != "30d" {
		t.Fatalf("unexpected FormatHistoryKeep output")
	}

	for input, want := range map[string]int64{"5GB": 5_000_000_000, "500MB": 500_000_000, "2GiB": 2 << 30, "off": HistoryLimitOff} {
		got, err := ParseHistoryLimit(input)
		if err != nil || got != want {
			t.Fatalf("ParseHistoryLimit(%q) = %d, %v; want %d", input, got, err, want)
		}
	}
	for _, bad := range []string{"", "0GB", "-5GB", "5", "abc"} {
		if _, err := ParseHistoryLimit(bad); err == nil {
			t.Errorf("ParseHistoryLimit(%q) should fail", bad)
		}
	}
	if FormatHistoryLimit(0) != "5 GB" || FormatHistoryLimit(HistoryLimitOff) != "off" || FormatHistoryLimit(500_000_000) != "500 MB" {
		t.Fatalf("unexpected FormatHistoryLimit output")
	}
}
