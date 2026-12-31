package text

import "testing"

func TestCleanRemovesWhatCanChangeATerminal(t *testing.T) {
	for in, want := range map[string]string{
		"plain\ttext\n":             "plain\ttext\n",
		"\x1b]52;c;aGk=\x07copy":    "]52;c;aGk=copy",
		"a\rb\x9b31mc":              "ab\uFFFD31mc",
		"\u009b31mred":              "31mred",
		"user\u202Egnp.exe\u2066 x": "usergnp.exe x",
	} {
		if got := Clean(in); got != want {
			t.Errorf("Clean(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLineAndCut(t *testing.T) {
	if got := Line("  a\n\tb  "); got != "a b" {
		t.Errorf("Line = %q", got)
	}
	if got := Cut("aé", 2); got != "a" {
		t.Errorf("Cut broke a character: %q", got)
	}
	if got := Cut("abc", 5); got != "abc" {
		t.Errorf("Cut = %q", got)
	}
}
