package tray

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/worker"
)

func TestMenus(t *testing.T) {
	for _, phase := range []string{"inactive", "available", "loading", "working", "paused", "problem"} {
		s := worker.Status{Phase: phase, Model: "one", Models: []worker.Model{{Name: "one", Selected: true, Fits: true}, {Name: "_bad<&>\x1b[2J", Fits: false}}, Detail: "_bad<test>\u202e"}
		s.Jobs = []worker.Running{{Name: "one", Since: time.Now().Add(-2 * time.Minute)}}
		items := menu(View{Local: &s})
		if len(items) < 7 || !strings.HasPrefix(strings.ToLower(items[0].Label), phase) {
			t.Fatal(phase, items)
		}
		var walk func([]Item)
		walk = func(entries []Item) {
			for _, x := range entries {
				if strings.ContainsAny(x.Label, "_&<>\x1b\u202e") {
					t.Fatal(x.Label)
				}
				walk(x.Children)
			}
		}
		walk(items)
	}
	got := menu(View{Local: &worker.Status{}, NeedsJoin: true})
	if len(got) != 1 || got[0].Action != "join" {
		t.Fatal(got)
	}
}

func TestWireLimits(t *testing.T) {
	bad := make([]byte, 16)
	bad[0], bad[1], bad[3] = 'l', 1, 1
	binary.LittleEndian.PutUint32(bad[4:], 1<<29)
	if _, err := readMessage(bytes.NewReader(bad)); err == nil {
		t.Fatal("accepted huge body")
	}
}

func TestLostBus(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	b.Close()
	if err := serve(context.Background(), a, Source{}); err == nil {
		t.Fatal("lost bus")
	}
}

func TestFakeBus(t *testing.T) {
	t.Run("duplicate", func(t *testing.T) { fakeBus(t, true) })
	t.Run("disconnect", func(t *testing.T) { fakeBus(t, false) })
}

func fakeBus(t *testing.T, duplicate bool) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, a, Source{}) }()
	b.SetDeadline(time.Now().Add(3 * time.Second))
	line := func() string {
		var s strings.Builder
		var ch [1]byte
		for {
			if _, err := io.ReadFull(b, ch[:]); err != nil {
				t.Fatal(err)
			}
			s.Write(ch[:])
			if ch[0] == '\n' {
				return s.String()
			}
		}
	}
	if !strings.HasPrefix(line(), "\x00AUTH EXTERNAL ") {
		t.Fatal("auth")
	}
	io.WriteString(b, "OK 11111111111111111111111111111111\r\n")
	if line() != "BEGIN\r\n" {
		t.Fatal("begin")
	}
	steps := []string{"Hello", "RequestName"}
	if !duplicate {
		steps = append(steps, "RequestName", "AddMatch", "NameHasOwner")
	}
	for i, name := range steps {
		req, err := readMessage(b)
		if err != nil || req.member != name {
			t.Fatal(name, err)
		}
		reply := message{kind: 2, reply: req.serial}
		switch name {
		case "Hello":
			reply.sig = "s"
			reply.body.str(":1.7")
		case "RequestName":
			reply.sig = "u"
			if duplicate {
				reply.body.u(3)
			} else {
				reply.body.u(1)
			}
		case "NameHasOwner":
			reply.sig = "b"
			reply.body.u(0)
		}
		if _, err = b.Write(reply.frame(uint32(i + 1))); err != nil {
			t.Fatal(err)
		}
	}
	b.Close()
	if err := <-done; (err == nil) != duplicate || ctx.Err() != nil {
		t.Fatal(err)
	}
}

func TestIconShapes(t *testing.T) {
	seen := map[string]bool{}
	for _, phase := range []string{"inactive", "loading", "available", "working", "paused", "problem"} {
		b := pixmap(phase, 22)
		if len(b) != 22*22*4 || seen[string(b)] {
			t.Error("missing distinct icon", phase)
		}
		seen[string(b)] = true
	}
}

func TestStaleEventAndGroup(t *testing.T) {
	l := layout{}
	s := worker.Status{Phase: "available", Model: "local"}
	l.update(View{Local: &s})
	id := l.root.Children[1].id
	m := message{kind: 1, serial: 1, path: menuPath, iface: menuIface, member: "EventGroup", sig: "a(isvu)", order: binary.LittleEndian}
	m.body.array(8, func() { m.body.u(id); m.body.str("clicked"); m.body.sig("s"); m.body.str(""); m.body.u(1) })
	actions := make(chan Item, 1)
	if reply := l.respond(m, actions); reply.kind != 2 || len(actions) != 1 {
		t.Fatal(reply)
	}
	<-actions
	s.Phase = "inactive"
	l.update(View{Local: &s})
	l.respond(m, actions)
	if len(actions) != 0 {
		t.Fatal("stale action")
	}
	for n := 0; n < len(m.body); n++ {
		short := m
		short.body = short.body[:n]
		if l.respond(short, actions).kind != 3 || len(actions) != 0 {
			t.Fatal(n)
		}
	}
}

func TestFirstOffer(t *testing.T) {
	s := worker.Status{Phase: "inactive", Model: "gone", Models: []worker.Model{{Name: "new"}}, Missing: []string{"Install GGUF"}}
	v := View{Local: &s}
	if items := menu(v); len(items) != 1 || items[0].Label != "Select Model" {
		t.Fatalf("cannot replace missing model: %v", items)
	}
	s.Phase = "problem"
	if items := menu(v); len(items) < 2 || !strings.Contains(items[0].Label, "Open Details") {
		t.Fatalf("hidden problem: %v", items)
	}
	s.Phase, s.Model, s.Missing = "inactive", "new", nil
	s.Models[0].Selected = true
	v.FirstOffer = true
	if items := menu(v); len(items) != 1 || items[0].Action != "available" || items[0].Value != "true" {
		t.Fatal("unexpected first offer", items)
	}
}

func TestPowerCustomChoices(t *testing.T) {
	var p worker.PowerState
	p.Settings.MinBattery, p.Settings.AskSeconds = 43, 90
	for _, group := range power(p)[3:] {
		checked := 0
		for _, opt := range group.Children {
			if opt.Checked {
				checked++
			}
		}
		if checked != 1 {
			t.Fatal(group.Label, checked)
		}
	}
}

func TestConfirmationDetails(t *testing.T) {
	items := menu(View{Confirm: "Join hub 192.0.2.1:7429?", ConfirmKey: "unique", Fingerprint: strings.Repeat("a", 64)})
	if len(items) != 5 || !strings.Contains(items[1].Label, strings.Repeat("a", 64)) || !strings.Contains(items[2].Label, "jobs") || items[3].Value != "unique" {
		t.Fatal(items)
	}
}

func TestMissingStepGuide(t *testing.T) {
	for _, step := range []string{
		"Install Bubblewrap. See docs/setup-linux.md.",
		"Install llama.cpp in /opt/llama. See docs/desktop.md.",
		"Put a GGUF file in /srv/models. See docs/models.md.",
	} {
		items := menu(View{Local: &worker.Status{Phase: "inactive", Missing: []string{step}}})
		want, _, _ := strings.Cut(step, " See docs/")
		if len(items) != 2 || items[0].Label != want || items[0].Action != "setup" ||
			items[1].Label != "https://github.com/ostermayer/sparequeue/blob/main/docs/desktop.md" || items[1].Action != "setup" {
			t.Fatal(items)
		}
	}
}
