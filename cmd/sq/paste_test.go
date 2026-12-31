package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSecretLine(t *testing.T) {
	for typed, want := range map[string]string{
		"sq1.abc\n":                            "sq1.abc",
		"sq1.abd\x7fc\r":                       "sq1.abc",
		"wrong\x15sq1.abc\n":                   "sq1.abc",
		"sq1.\x1b[200~abc\n":                   "",
		"sq1.\x13abc\n":                        "",
		strings.Repeat("A", maxPaste+1) + "\n": "",
	} {
		var line secretLine
		done := false
		for i := 0; i < len(typed) && !done; i++ {
			var err error
			if done, err = line.add(typed[i]); err != nil {
				t.Fatal(err)
			}
		}
		if got := line.value(); !done || got != want {
			t.Errorf("%.20q gave %.20q", typed, got)
		}
	}
	if _, err := new(secretLine).add(ctrlC); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if _, err := new(secretLine).add(ctrlD); !errors.Is(err, io.EOF) {
		t.Error(err)
	}
}
