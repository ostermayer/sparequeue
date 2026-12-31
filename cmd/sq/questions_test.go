package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestQuestions(t *testing.T) {
	for _, q := range []struct {
		input     string
		yes, want bool
	}{{"\n", true, true}, {"\n", false, false}, {"no\n", true, false}, {"wrong\ny\n", false, true}} {
		var out bytes.Buffer
		a := dialog(strings.NewReader(q.input), &out)
		if got, err := a.confirm(t.Context(), "Join?", q.yes); err != nil || got != q.want {
			t.Error(q, got, err)
		}
	}
	for _, entry := range []string{"", "junk\n", "9\n"} {
		a := dialog(strings.NewReader(entry), io.Discard)
		if _, err := a.selectOne(t.Context(), "Role", []string{"hub", "worker"}, 0); !errors.Is(err, io.EOF) {
			t.Error(entry, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := dialog(strings.NewReader("\n"), io.Discard).confirm(ctx, "Start now?", true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
