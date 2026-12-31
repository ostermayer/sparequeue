package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
)

func extractJoinCode(t *testing.T, log string) string {
	t.Helper()
	const prefix = "Type this code on your hub: "
	idx := strings.Index(log, prefix)
	if idx < 0 {
		t.Fatalf("missing join code in output:\n%s", log)
	}
	rest := log[idx+len(prefix):]
	line, _, _ := strings.Cut(rest, "\n")
	code, ok := pool.NormalizeJoinCode(strings.TrimSpace(line))
	if !ok {
		t.Fatalf("invalid join code line %q", line)
	}
	return code
}

func joinScriptApprove(t *testing.T, i *installation, hubRoot, token string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, i.binary, "join", "-")
	cmd.Stdin = strings.NewReader(token)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pw.Close()
	outCh := make(chan string, 1)
	codeCh := make(chan string, 1)
	go func() {
		var buf strings.Builder
		tmp := make([]byte, 4096)
		sentCode := false
		for {
			n, rerr := pr.Read(tmp)
			if n > 0 {
				buf.Write(tmp[:n])
				if !sentCode && strings.Contains(buf.String(), "Waiting for approval") {
					codeCh <- extractJoinCode(t, buf.String())
					sentCode = true
				}
			}
			if rerr != nil {
				break
			}
		}
		pr.Close()
		outCh <- buf.String()
	}()
	var code string
	select {
	case code = <-codeCh:
	case out := <-outCh:
		_ = cmd.Wait()
		t.Fatalf("sq join - exited before printing matching code:\n%s", out)
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatalf("timed out waiting for join code: %v", ctx.Err())
	}
	store, err := pool.Open(hubRoot)
	if err != nil {
		t.Fatal(err)
	}
	var name string
	i.until("pending worker", func() bool {
		list, _ := store.Pending(time.Now())
		if len(list) > 0 {
			name = list[len(list)-1].Name
			return true
		}
		return false
	})
	hubCmd := exec.CommandContext(ctx, i.binary, "workers", "accept", name, code)
	hubDir := filepath.Dir(hubRoot)
	hubCmd.Env = append(os.Environ(),
		"HOME="+hubDir,
		"XDG_CONFIG_HOME="+hubDir,
		"XDG_STATE_HOME="+hubDir,
		"XDG_RUNTIME_DIR="+filepath.Join(hubDir, "r"),
	)
	if out, err := hubCmd.CombinedOutput(); err != nil {
		t.Fatalf("sq workers accept %s: %v\n%s", name, err, out)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("sq join - failed: %v\n%s", err, <-outCh)
	}
	return <-outCh
}

func TestJoinGuardCLIArgsPublicAndWorkersList(t *testing.T) {
	// Parse accept (both 1-arg and 2-arg code), refuse, and join --public.
	c, err := parse([]string{"workers", "accept", "gpu-1", "482", "913"})
	if err != nil || c.sub != "accept" || c.name != "gpu-1" || c.message != "482913" {
		t.Fatalf("accept 2-arg: %+v err=%v", c, err)
	}
	c, err = parse([]string{"workers", "accept", "gpu-1", "482913"})
	if err != nil || c.message != "482913" {
		t.Fatalf("accept 1-arg: %+v err=%v", c, err)
	}
	if _, err := parse([]string{"workers", "accept", "gpu-1", "abc"}); err == nil {
		t.Fatal("accepted non-digit code")
	}
	c, err = parse([]string{"workers", "refuse", "gpu-1"})
	if err != nil || c.sub != "refuse" || c.name != "gpu-1" {
		t.Fatalf("refuse: %+v err=%v", c, err)
	}
	c, err = parse([]string{"join", "--public", "-"})
	if err != nil || !c.public || !c.script {
		t.Fatalf("join --public -: %+v err=%v", c, err)
	}

	// sq join - refuses public IP or hostname without --public.
	sec, _, _ := pool.NewSecret()
	fp := strings.Repeat("a", 64)
	for _, addr := range []string{"198.51.100.20:7429", "hub.example.com:7429"} {
		tok, err := pool.EncodeInvite(pool.Invite{Address: addr, Fingerprint: fp, Secret: sec})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = (command{action: "join", script: true}).runJoin(t.Context(), config.Paths{State: t.TempDir()}, nil, strings.NewReader(tok), &out)
		if err == nil || !strings.Contains(err.Error(), "--public") {
			t.Fatalf("public address %s not refused without --public: %v", addr, err)
		}
	}

	// sq workers lists pending worker without leaking the 6-digit code, and refuse works offline.
	state := t.TempDir()
	store, err := pool.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.SetListen("127.0.0.1:7429", false)
	now := time.Now()
	tok, _, _, err := store.CreateInvite("pend-1", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	inv, _ := pool.ParseInvite(tok)
	pub, _, _ := ed25519.GenerateKey(nil)
	burned, _ := store.BurnInvite(inv.Secret, "pend-1", "10.0.0.8", now)
	_, err = store.AddPending(burned, "pend-1", "10.0.0.8", pub, "482913", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	paths := config.Paths{State: state, Run: filepath.Join(state, "run")}
	if err := (command{action: "workers", sub: "workers"}).runPoolHub(t.Context(), paths, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "pend-1") || !strings.Contains(out.String(), "10.0.0.8") || strings.Contains(out.String(), "482913") || strings.Contains(out.String(), "482 913") {
		t.Fatalf("sq workers output bad or leaked code:\n%s", out.String())
	}
	out.Reset()
	if err := (command{action: "workers", sub: "refuse", name: "pend-1"}).runPoolHub(t.Context(), paths, nil, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Refused pending worker pend-1") {
		t.Fatalf("unexpected refuse output: %s", out.String())
	}
}
