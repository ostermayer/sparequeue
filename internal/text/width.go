package text

import (
	"strings"
	"unicode"
)

const maxMarks = 2 // combining characters on one letter. More of them would cover the lines around it.

// wide are the characters that a terminal draws two columns wide.
var wide = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x1100, 0x115F, 1}, {0x231A, 0x231B, 1}, {0x2329, 0x232A, 1}, {0x23E9, 0x23EC, 1}, {0x23F0, 0x23F3, 3},
		{0x25FD, 0x25FE, 1}, {0x2600, 0x27BF, 1}, {0x2B1B, 0x2B1C, 1}, {0x2B50, 0x2B55, 5}, {0x2E80, 0x303E, 1},
		{0x3041, 0xA4CF, 1}, {0xA960, 0xA97F, 1}, {0xAC00, 0xD7A3, 1}, {0xF900, 0xFAFF, 1}, {0xFE10, 0xFE19, 1},
		{0xFE30, 0xFE6F, 1}, {0xFF00, 0xFF60, 1}, {0xFFE0, 0xFFE6, 1},
	},
	R32: []unicode.Range32{
		{0x16FE0, 0x18DFF, 1}, {0x1AFF0, 0x1B2FF, 1}, {0x1F000, 0x1FAFF, 1}, {0x20000, 0x3FFFD, 1},
	},
}

// runeWidth is a safe guess: where terminals differ, it is the larger width. So a line can be too short, never too long.
func runeWidth(r rune) int {
	switch {
	case unicode.In(r, unicode.Mn, unicode.Me):
		return 0
	case unicode.Is(wide, r):
		return 2
	}
	return 1
}

// Width counts the columns of a clean line.
func Width(s string) int {
	total := 0
	for _, r := range s {
		total += runeWidth(r)
	}
	return total
}

// Fit makes one line of at most the given number of columns. A cut line ends with "~".
func Fit(s string, columns int) string {
	s = limitMarks(Line(s))
	if Width(s) <= columns {
		return s
	}
	if columns < 1 {
		return ""
	}
	used := 0
	for i, r := range s {
		if used += runeWidth(r); used > columns-1 {
			return s[:i] + "~"
		}
	}
	return s
}

// Pad is Fit, filled up with spaces to exactly the given number of columns.
func Pad(s string, columns int) string {
	s = Fit(s, columns)
	return s + strings.Repeat(" ", max(columns-Width(s), 0))
}

func limitMarks(s string) string {
	marks := 0
	return LimitMarks(s, &marks)
}

// LimitMarks also carries a run of marks across writes to a terminal.
func LimitMarks(s string, marks *int) string {
	return strings.Map(func(r rune) rune {
		if runeWidth(r) > 0 {
			*marks = 0
			return r
		}
		// U+FE0F would make some characters wider
		if *marks++; *marks > maxMarks || r == '\uFE0F' {
			return -1
		}
		return r
	}, s)
}

// Wrap breaks a text into lines of at most the given number of columns, at spaces where possible.
func Wrap(s string, columns int) []string {
	columns = max(columns, 2)
	var lines []string
	for paragraph := range strings.SplitSeq(limitMarks(Clean(s)), "\n") {
		lines = append(lines, wrapParagraph([]rune(strings.ReplaceAll(paragraph, "\t", "    ")), columns)...)
	}
	return lines
}

func wrapParagraph(runes []rune, columns int) []string {
	var lines []string
	for {
		used, end, space := 0, 0, 0
		for end < len(runes) && used+runeWidth(runes[end]) <= columns {
			if runes[end] == ' ' {
				space = end
			}
			used += runeWidth(runes[end])
			end++
		}
		if end == len(runes) {
			return append(lines, strings.TrimRight(string(runes), " "))
		}
		if runes[end] == ' ' {
			space = end
		}
		if space > 0 {
			end = space
		}
		lines = append(lines, strings.TrimRight(string(runes[:end]), " "))
		if runes = runes[end:]; space > 0 {
			runes = runes[1:]
		}
	}
}
