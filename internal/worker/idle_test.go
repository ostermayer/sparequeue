package worker

import (
	"testing"
	"time"
)

func TestIdleControl(t *testing.T) {
	now := time.Now()
	c := control{lastAction: now}
	if c.idle(now) {
		t.Fatal("too early")
	}
	now = now.Add(time.Minute)
	if !c.idle(now) {
		t.Fatal("control stayed alive")
	}
	c.observer = now.Add(time.Second)
	if c.idle(now) {
		t.Fatal("tray still watching")
	}
	c.observer = time.Time{}
	c.proxy = newProxy("local", 1)
	if c.idle(now) {
		t.Fatal("active worker")
	}
	c.proxy = nil
	c.joining = make(chan struct{})
	if c.idle(now) {
		t.Fatal("join active")
	}
}
