package text

import (
	"slices"
	"strings"
	"testing"
)

func TestFitCountsColumns(t *testing.T) {
	for _, test := range []struct {
		in      string
		columns int
		want    string
	}{
		{"plain", 5, "plain"},
		{"plain text", 6, "plain~"},
		{"日本語", 6, "日本語"},
		{"日本語", 5, "日本~"},
		{"日本語", 4, "日~"},
		{"e\u0301e\u0301", 2, "e\u0301e\u0301"},
		{"a" + strings.Repeat("\u0301", 50) + "b", 2, "a\u0301\u0301b"},
		{"a\x1b[2J\nb", 9, "a[2J b"},
		{"abc", 0, ""},
	} {
		got := Fit(test.in, test.columns)
		if got != test.want || Width(got) > test.columns {
			t.Errorf("Fit(%q, %d) = %q", test.in, test.columns, got)
		}
	}
	if got := Pad("日本", 6); got != "日本  " {
		t.Errorf("Pad = %q", got)
	}
}

func TestWrap(t *testing.T) {
	got := Wrap("one two three\n\n日本語x averylongword\x1b[H", 7)
	want := []string{"one two", "three", "", "日本語x", "averylo", "ngword[", "H"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

func FuzzFitAndWrap(f *testing.F) {
	f.Add("a日\u0301\x1b[31m  b", 3)
	f.Fuzz(func(t *testing.T, s string, columns int) {
		columns = columns&0xFF + 2
		for _, line := range append(Wrap(s, columns), Fit(s, columns)) {
			if Width(line) > columns || strings.ContainsAny(line, "\x1b\r\n\a\b") {
				t.Errorf("%q has %d columns, not %d", line, Width(line), columns)
			}
		}
	})
}
