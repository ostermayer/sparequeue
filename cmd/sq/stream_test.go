package main

import (
	"bytes"
	"context"
	"github.com/ostermayer/sparequeue/internal/files"
	"github.com/ostermayer/sparequeue/internal/queue"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTerminalStream(t *testing.T) {
	var b bytes.Buffer
	w := terminal{to: &b}
	for _, part := range []string{"\xe2", "\x82\xac", strings.Repeat("\u0300", 20)} {
		w.Write([]byte(part))
	}
	if b.String() != "€\u0300\u0300" {
		t.Error(b.String())
	}
	b.Reset()
	if err := show(&w, queue.Job{Reason: "a\u200db"}, true); err != nil || !strings.Contains(b.String(), "a\u200db") {
		t.Error("json changed", b.String())
	}
}
func TestHyphenModel(t *testing.T) {
	if c, err := parse(strings.Fields("add --kind task --model=-file j -")); err != nil || c.model != "-file" {
		t.Error(err)
	}
}
func TestOneHubPerState(t *testing.T) {
	i := install(t)
	os.MkdirAll(i.paths.State, 0700)
	l, err := files.Lock(filepath.Join(i.paths.State, "hub.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(i.ctx, time.Second)
	defer cancel()
	var out bytes.Buffer
	if run(ctx, []string{"hub", "run"}, &out, &out) != 1 || !strings.Contains(out.String(), "already runs") {
		t.Fatalf("hub ignored state lock: %s", out.String())
	}
}
