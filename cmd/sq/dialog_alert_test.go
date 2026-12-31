package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrayJoinDialogUsesAppContextNotBusContext(t *testing.T) {
	binDir := t.TempDir()
	zenity := filepath.Join(binDir, "zenity")
	script := "#!/bin/sh\nsleep 0.15\necho sq1.invalid-but-arrived\n"
	if err := os.WriteFile(zenity, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// Restrict PATH so clipboardTools() finds no clipboard tool and falls back to zenity.
	t.Setenv("PATH", binDir+":/usr/bin:/bin")
	t.Setenv("WAYLAND_DISPLAY", "")
	// Ensure no xclip/xsel in binDir; if /usr/bin has xclip/xsel, use only binDir with /bin/sh via direct exec.
	t.Setenv("PATH", binDir)
	// Write a tiny wrapper that uses /bin/sleep or built-in read timeout? /bin/sh is invoked by shebang directly!
	if err := os.WriteFile(zenity, []byte("#!/bin/sh\n/bin/sleep 0.15\necho sq1.testtoken\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	appCtx, cancelApp := context.WithCancel(t.Context())
	defer cancelApp()
	busCtx, cancelBus := context.WithCancel(t.Context())

	c := &iconController{appCtx: appCtx}
	if err := c.prepareJoin(busCtx); err != nil {
		t.Fatalf("prepareJoin: %v", err)
	}
	if c.dialogCh == nil {
		t.Fatal("expected async dialogCh")
	}
	// Cancel the per-bus-connection context right away; dialog must survive until appCtx/completion.
	cancelBus()
	select {
	case res := <-c.dialogCh:
		if res.err != nil || res.token != "sq1.testtoken" {
			t.Fatalf("dialog killed by busCtx cancel: token=%q err=%v", res.token, res.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dialog")
	}
}

func TestUIActionIsInAsks(t *testing.T) {
	if !(command{action: "ui"}).asks() {
		t.Fatal(`command{action: "ui"}.asks() = false, want true`)
	}
}

func TestInviteAlertAllowsNamedAfterUnnamed(t *testing.T) {
	// Verify checkInviteUsedAlerts does not set alertedUsed on an unnamed alert,
	// so a later named alert still prompts.
	var alertedUsed, alertedAnon bool
	var prompted []string
	prompt := func(name string) error {
		prompted = append(prompted, name)
		return nil
	}
	if err := handleUsedInviteAlert("", &alertedUsed, &alertedAnon, prompt); err != nil {
		t.Fatal(err)
	}
	if alertedUsed {
		t.Fatal("unnamed alert set alertedUsed=true")
	}
	// Second unnamed alert is deduplicated.
	if err := handleUsedInviteAlert("", &alertedUsed, &alertedAnon, prompt); err != nil {
		t.Fatal(err)
	}
	if len(prompted) != 1 {
		t.Fatalf("unnamed alert repeated: %v", prompted)
	}
	// Subsequent named alert must still prompt and set alertedUsed=true.
	if err := handleUsedInviteAlert("w1", &alertedUsed, &alertedAnon, prompt); err != nil {
		t.Fatal(err)
	}
	if !alertedUsed || len(prompted) != 2 || prompted[1] != "w1" {
		t.Fatalf("named alert suppressed: alertedUsed=%t prompted=%v", alertedUsed, prompted)
	}
	_ = bytes.Buffer{}
}
