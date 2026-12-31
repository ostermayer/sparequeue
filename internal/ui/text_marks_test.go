package ui

import (
	"strings"
	"testing"
)

func TestClipCleanAndPadCleanLimitMarks(t *testing.T) {
	// Stacked combining marks and U+FE0F on a highlighted row must be limited by clipClean/padClean.
	raw := "a" + strings.Repeat("\u0301", 20) + "\ufe0f" + "b"
	got := padClean(raw, 10)
	if strings.Count(got, "\u0301") > 2 || strings.ContainsRune(got, '\ufe0f') {
		t.Fatalf("padClean bypassed text.LimitMarks: %q", got)
	}
}
