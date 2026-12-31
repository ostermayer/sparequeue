package ui

import "strings"

// 256-colour index 209 (#ff875f) is the closest match to the site accent #ff8b70.
const (
	sgrReset   = "\x1b[0m"
	sgrBold    = "\x1b[1m"
	sgrDim     = "\x1b[2m"
	sgrReverse = "\x1b[7m"
	sgrAccent  = "\x1b[38;5;209m"
)

type palette struct {
	color bool
}

func (p palette) paint(code, s string) string {
	if !p.color || s == "" {
		return s
	}
	return code + s + sgrReset
}

func (p palette) bold(s string) string     { return p.paint(sgrBold, s) }
func (p palette) dim(s string) string      { return p.paint(sgrDim, s) }
func (p palette) accent(s string) string   { return p.paint(sgrAccent, s) }
func (p palette) selected(s string) string { return p.paint(sgrReverse, s) }

// frame turns exact screen lines into one write that redraws without scrolling the last row.
func frame(lines []string) string {
	var b strings.Builder
	b.WriteString("\x1b[H")
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
		b.WriteString("\x1b[K")
	}
	return b.String()
}
