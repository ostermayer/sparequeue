package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/ostermayer/sparequeue/internal/hub"
	"github.com/ostermayer/sparequeue/internal/pool"
	"github.com/ostermayer/sparequeue/internal/tray"
	"github.com/ostermayer/sparequeue/internal/worker"
)

const noClipboard = "Install wl-clipboard, xclip or xsel to use the clipboard."

var joinDialogTimeout = 2 * time.Minute

type joinDialogResult struct {
	token string
	err   error
}

type clipboard struct{ read, write, clear []string }

func clipboardTools() clipboard {
	has := func(name string) bool { _, err := exec.LookPath(name); return err == nil }
	if os.Getenv("WAYLAND_DISPLAY") != "" && has("wl-paste") && has("wl-copy") {
		return clipboard{[]string{"wl-paste", "--no-newline"}, []string{"wl-copy"}, []string{"wl-copy", "--clear"}}
	}
	if has("xclip") {
		return clipboard{[]string{"xclip", "-selection", "clipboard", "-out"}, []string{"xclip", "-selection", "clipboard", "-in"}, nil}
	}
	if has("xsel") {
		return clipboard{[]string{"xsel", "--clipboard", "--output"}, []string{"xsel", "--clipboard", "--input"}, []string{"xsel", "--clipboard", "--clear"}}
	}
	return clipboard{}
}

func (c clipboard) copy(ctx context.Context, data string) error {
	args := c.write
	if data == "" && len(c.clear) > 0 {
		args = c.clear
	}
	if len(args) == 0 {
		return errors.New(noClipboard)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(data)
	return cmd.Run()
}

type limitedBuf struct {
	b    []byte
	over bool
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	limit := pool.MaxInviteBytes + 64
	if len(l.b)+len(p) > limit {
		l.over = true
	}
	if rem := limit - len(l.b); rem > 0 {
		l.b = append(l.b, p[:min(len(p), rem)]...)
	}
	return len(p), nil
}

func paste(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.WaitDelay = 200 * time.Millisecond
	var buf limitedBuf
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil || buf.over {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("cannot read invite")
	}
	return strings.TrimSpace(string(buf.b)), nil
}

func (c *iconController) prepareJoin(ctx context.Context) error {
	c.reset()
	clip := clipboardTools()
	var token string
	var err error
	if len(clip.read) > 0 {
		short, cancel := context.WithTimeout(ctx, 3*time.Second)
		token, err = paste(short, clip.read)
		cancel()
	}
	if token == "" || err != nil {
		args := []string{"zenity", "--entry", "--title=SpareQueue", "--text=Paste the invite"}
		if _, err := exec.LookPath("zenity"); err != nil {
			if _, err = exec.LookPath("kdialog"); err != nil {
				c.notice = noClipboard
				return errors.New(noClipboard)
			}
			args = []string{"kdialog", "--inputbox", "Paste the invite"}
		}
		// Run zenity/kdialog off the poll loop with a 2-minute timeout on the whole tray context.
		base := c.appCtx
		if base == nil {
			base = ctx
		}
		dCtx, cancel := context.WithTimeout(base, joinDialogTimeout)
		ch := make(chan joinDialogResult, 1)
		c.dialogCancel, c.dialogCh = cancel, ch
		go func() {
			defer cancel()
			tok, derr := paste(dCtx, args)
			ch <- joinDialogResult{token: tok, err: derr}
		}()
		return nil
	}
	return c.applyJoinToken(token, clip)
}

func (c *iconController) consumeJoinDialog() {
	if c.dialogCh == nil {
		return
	}
	select {
	case res := <-c.dialogCh:
		c.dialogCh, c.dialogCancel = nil, nil
		if res.err != nil {
			if errors.Is(res.err, context.DeadlineExceeded) {
				c.notice = "Invite prompt timed out."
			}
			return
		}
		_ = c.applyJoinToken(res.token, clipboard{})
	default:
	}
}

func (c *iconController) applyJoinToken(token string, clip clipboard) error {
	inv, err := pool.ParseInvite(token)
	if err != nil {
		c.notice = "Copy a valid invite and try again."
		return err
	}
	c.clip = clip
	c.fingerprint = inv.Fingerprint
	allAddrs := strings.Join(append([]string{inv.Address}, inv.Alternates...), ", ")
	if nonPriv, pubAddrs := pool.InviteNeedsPublicConfirm(inv); nonPriv {
		c.publicWarn = strings.Join(pubAddrs, ", ")
		c.joinPublic = true
	}
	c.ask(tray.Item{Action: "join", Value: token}, "Join hub "+allAddrs+"?")
	return nil
}

func (c *iconController) join(ctx context.Context) error {
	token := c.pending.Value
	res, err := redeem(ctx, c.paths, token, c.cfg.Worker.Name, c.joinPublic)
	if err != nil {
		return err
	}
	if len(c.clip.read) > 0 {
		short, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if current, err := paste(short, c.clip.read); err == nil && current == token {
			_ = c.clip.copy(ctx, "")
		}
	}
	if res.Pending != nil {
		c.pollStopped = ""
		c.notice = "Type this code on your hub: " + pool.FormatJoinCode(res.Pending.Code)
		return nil
	}
	if res.Joined != nil {
		c.firstOffer = true
		c.notice = "Joined hub " + res.Joined.HubAddress + ". Its jobs use this model."
	}
	return nil
}

func (c *iconController) runInvite(ctx context.Context) error {
	clip := clipboardTools()
	if len(clip.write) == 0 {
		c.notice = noClipboard
		return errors.New(noClipboard)
	}
	if _, err := hub.AskStatus(ctx, c.paths); err != nil {
		c.notice = "Start the hub before inviting a computer."
		return err
	}
	store, err := pool.Open(c.paths.State)
	if err != nil {
		return err
	}
	if err := chooseNetwork(ctx, store, io.Discard); err != nil {
		return err
	}
	inv, err := issue(ctx, c.paths, store, c.cfg, "")
	if err != nil {
		return err
	}
	if err := clip.copy(ctx, inv.Token); err != nil {
		return err
	}
	c.notice = "Invite copied. The worker can see code in its jobs."
	return nil
}

func pendingKey(p *pool.PendingJoin) string {
	return p.HubFingerprint + "|" + p.WorkerName + "|" + p.Code + "|" + p.Created.Format(time.RFC3339Nano)
}

func (c *iconController) pollPending(ctx context.Context, s *worker.Status) {
	if s.Joined != nil || s.Pending == nil {
		c.pollStart, c.lastPoll, c.pollFailures, c.pollStopped = time.Time{}, time.Time{}, 0, ""
		return
	}
	key := pendingKey(s.Pending)
	if c.pollStopped == key {
		return
	}
	if c.pollStopped != "" {
		c.pollStopped, c.pollStart, c.lastPoll, c.pollFailures = "", time.Time{}, time.Time{}, 0
	}
	now := time.Now()
	if c.pollStart.IsZero() {
		c.pollStart = now
	}
	delay := 2 * time.Second
	if now.Sub(c.pollStart) >= time.Minute {
		delay = 10 * time.Second
	}
	if !c.lastPoll.IsZero() && now.Sub(c.lastPoll) < delay {
		return
	}
	c.lastPoll = now
	st, joined, err := pollJoinControl(ctx, c.paths)
	switch st {
	case "approved":
		c.pollFailures, c.pollStopped = 0, ""
		s.Joined, s.Pending = &joined, nil
		c.firstOffer = true
		c.notice = "Joined hub " + joined.HubAddress + ". Its jobs use this model."
		worker.Notify(ctx, c.notice)
	case "pending":
		c.pollFailures = 0
		if c.notice == hubUnreachableNotice {
			c.notice = ""
		}
	case "refused":
		c.pollFailures, c.pollStopped, s.Pending = 0, "", nil
		c.notice = "The hub refused this join request. Local join state removed."
		worker.Notify(ctx, c.notice)
	case "unknown":
		c.pollFailures, c.pollStopped = 0, key
		if err != nil {
			c.notice = err.Error()
		}
	default:
		if err == nil {
			return
		}
		if errors.Is(err, pool.ErrNoPending) || strings.Contains(err.Error(), pool.ErrNoPending.Error()) {
			c.pollFailures = 0
			if j, ok := joinedAfterPending(c.paths.State, s.Pending.HubFingerprint); ok {
				s.Joined, s.Pending = &j, nil
				c.firstOffer = true
			} else {
				s.Pending = nil
			}
			return
		}
		if unrecoverableJoinPollErr(err) {
			c.pollFailures = 0
			c.notice = err.Error()
			return
		}
		c.pollFailures++
		if c.pollFailures == 3 {
			c.notice = hubUnreachableNotice
		}
	}
}
