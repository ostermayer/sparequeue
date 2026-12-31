package ui

import (
	"path/filepath"
	"testing"

	"github.com/ostermayer/sparequeue/internal/config"
	"github.com/ostermayer/sparequeue/internal/pool"
)

func TestCreateInviteFailsWhenHubNotRunning(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	run := filepath.Join(dir, "run")
	store, err := pool.Open(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetListen("127.0.0.1:17429", false); err != nil {
		t.Fatal(err)
	}
	local := Local{Paths: config.Paths{State: state, Run: run}}
	if tok, _, _, err := local.CreateInvite(t.Context()); err == nil {
		t.Fatalf("CreateInvite succeeded with stopped hub, got token=%q", tok)
	}
	hs, err := store.HubState()
	if err != nil {
		t.Fatal(err)
	}
	if len(hs.Invites) != 0 {
		t.Fatalf("CreateInvite persisted %d unusable invite(s) while hub was stopped", len(hs.Invites))
	}
}
