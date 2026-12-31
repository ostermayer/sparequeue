package pool

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNetworkChoices(t *testing.T) {
	var ifs []net.Interface
	for i, name := range strings.Fields("docker0 br-d virbr0 veth1 podman0 cni0 lxc0 vmnet1 bridge100 en1 en0 wg0 wt0 tailscale0 tun0 utun1 zt1 nebula0 cable vpn6 cgnat") {
		flags := net.FlagUp
		if name == "cable" {
			flags |= net.FlagPointToPoint
		}
		ifs = append(ifs, net.Interface{Index: i + 1, Name: name, Flags: flags})
	}
	choices, err := networks(ifs, func(i net.Interface) ([]net.Addr, error) {
		ip := net.IPv4(10, 1, 2, byte(i.Index))
		if i.Name == "vpn6" {
			ip = net.ParseIP("fd00::1")
		}
		if i.Name == "cgnat" {
			ip = net.ParseIP("100.64.0.2")
		}
		return []net.Addr{&net.IPNet{IP: ip}}, nil
	}, netip.MustParseAddr("10.1.2.11"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range choices {
		names = append(names, c.Interface)
	}
	if strings.Join(names, " ") != "wg0 wt0 tailscale0 tun0 utun1 zt1 nebula0 cable cgnat en0 en1 vpn6" {
		t.Fatal(names)
	}
}

func TestInviteRoutesAndRefresh(t *testing.T) {
	env := startTestHub(t, nil)
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	first := dead.Addr().String()
	dead.Close()
	if err = env.store.SetAddresses([]string{first, env.addr}, false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err := env.store.CreateInvite("", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	state := shortDir(t)
	j, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), state, token, "one")
	if err != nil || j.HubAddress != env.addr || !slices.Equal(j.Alternates, []string{first}) {
		t.Fatal(j, err)
	}
	key := func() string {
		b, err := os.ReadFile(filepath.Join(state, "pool", "worker-key.pem"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	old := key()
	next, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback")
	}
	defer next.Close()
	go env.server.Serve(t.Context(), next)
	address := next.Addr().String()
	if err = env.store.SetAddresses([]string{address}, false); err != nil {
		t.Fatal(err)
	}
	token, _, _, err = env.store.CreateInvite("", nil, *env.now.Load())
	if err != nil {
		t.Fatal(err)
	}
	if state, err := env.store.HubState(); err != nil || !state.Workers[0].NeedsAddress {
		t.Fatal("no address reminder")
	}
	refreshed, err := joinAndApprove(t.Context(), env.store, nil, *env.now.Load(), state, token, "changed")
	if err != nil || refreshed.WorkerName != "one" || refreshed.HubAddress != address || !refreshed.Joined.Equal(j.Joined) || old != key() {
		t.Fatal(refreshed, err)
	}
	if state, err := env.store.HubState(); err != nil || state.Workers[0].NeedsAddress {
		t.Fatal("stale address reminder")
	}
	// Address refresh checks and burns the invite so it cannot be reused by another computer.
	if _, err := StartJoin(t.Context(), shortDir(t), token, "two"); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("refresh did not burn the invite: %v", err)
	}
	other := startTestHub(t, nil)
	inv, _ := ParseInvite(token)
	inv.Address = other.addr
	impostor, err := EncodeInvite(inv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartJoin(t.Context(), state, impostor, ""); err == nil {
		t.Fatal("accepted another key")
	}
	store, _ := Open(state)
	saved, _ := store.LoadJoined()
	if saved.HubAddress != address {
		t.Fatal(saved)
	}
}
