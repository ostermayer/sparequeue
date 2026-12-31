// Package text makes text from a model safe to show.
package text

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Clean removes what could change a terminal or reorder a line: control characters except line breaks and tabs,
// and invisible format characters, for example those that switch the writing direction.
func Clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
}

// Line is Clean for text that must stay on one line.
func Line(s string) string {
	return strings.Join(strings.Fields(Clean(s)), " ")
}

// Cut shortens s to at most limit bytes, without breaking a character.
func Cut(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}
