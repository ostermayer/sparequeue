// Package pool joins remote workers to a hub with one-time invites and mutual TLS 1.3.
package pool

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// DefaultPort is used when the first invite enables listening without an explicit address.
const DefaultPort = 7429

// CGNAT / Tailscale range; netip.Addr.IsPrivate omits it.
var cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

// ValidateListen checks a hub listen address. Public addresses and wildcard binds need allowPublic.
// Set allowZeroPort for tests that bind port 0.
func ValidateListen(address string, allowPublic, allowZeroPort bool) (normalized string, isPublic bool, err error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return "", false, fmt.Errorf("invalid address %q: use ADDRESS:PORT", address)
	}
	port, err := strconv.Atoi(portText)
	minPort := 1
	if allowZeroPort {
		minPort = 0
	}
	if err != nil || port < minPort || port > 65535 {
		return "", false, fmt.Errorf("invalid port %q", portText)
	}
	if host == "" {
		if !allowPublic {
			return "", true, errors.New("binding all interfaces requires --public")
		}
		return net.JoinHostPort("", portText), true, nil
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "", false, fmt.Errorf("listen address %q must be a numeric IP address", host)
	}
	if addr.Zone() != "" {
		return "", false, fmt.Errorf("listen address %q must not include an IPv6 zone", host)
	}
	addr = addr.Unmap()
	if !IsPrivateAddr(addr) {
		isPublic = true
		if !allowPublic {
			return "", true, fmt.Errorf("%s is not a private network address; pass --public to bind it", addr)
		}
	}
	return net.JoinHostPort(addr.String(), portText), isPublic, nil
}

// IsPrivateAddr reports whether addr is a specific loopback, LAN, link-local, or VPN/CGNAT IP.
func IsPrivateAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || cgnatPrefix.Contains(addr)
}

// isWildcardListen reports whether address binds all interfaces (:PORT, 0.0.0.0:PORT, [::]:PORT).
func isWildcardListen(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Unmap().IsUnspecified()
}

// matchesListenAddress reports whether local matches any configured listen address,
// accepting wildcard listeners (:PORT, 0.0.0.0:PORT, [::]:PORT) with the same port and family.
func matchesListenAddress(configured []string, local string) bool {
	localAP, err := netip.ParseAddrPort(local)
	if err != nil {
		return slices.Contains(configured, local)
	}
	localAddr := localAP.Addr().Unmap()
	for _, cfg := range configured {
		if cfg == local {
			return true
		}
		host, portText, err := net.SplitHostPort(cfg)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portText)
		if err != nil || uint16(port) != localAP.Port() {
			continue
		}
		if host == "" {
			return true
		}
		cfgAddr, err := netip.ParseAddr(host)
		if err != nil {
			continue
		}
		if cfgAddr.IsUnspecified() {
			if (cfgAddr.Is4() && localAddr.Is4()) || (cfgAddr.Is6() && localAddr.Is6()) {
				return true
			}
			continue
		}
		if cfgAddr.Unmap() == localAddr {
			return true
		}
	}
	return false
}

// DefaultPrivateAddress picks a non-loopback private address on this computer for the first invite.
func DefaultPrivateAddress() (string, error) {
	addrs, err := Networks()
	if err != nil {
		return "", err
	}
	return addrs[0].Address, nil
}

type Network struct {
	Address, Interface string
	VPN                bool
}

func Networks() ([]Network, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	// UDP connect asks the kernel which local address it would use. No packet is sent.
	var preferred netip.Addr
	if c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9}); err == nil {
		preferred = c.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap()
		c.Close()
	}
	return networks(ifaces, func(i net.Interface) ([]net.Addr, error) { return i.Addrs() }, preferred)
}
func hasPrefix(name string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}
func networks(ifaces []net.Interface, addrsOf func(net.Interface) ([]net.Addr, error), preferred netip.Addr) ([]Network, error) {
	var groups [6][]Network
	seen := map[netip.Addr]bool{}
	for _, i := range ifaces {
		name := strings.ToLower(i.Name)
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || hasPrefix(name, "docker", "br-", "virbr", "veth", "podman", "cni", "lxc", "vmnet", "bridge") {
			continue
		}
		vpn := i.Flags&net.FlagPointToPoint != 0 || hasPrefix(name, "tailscale", "wt", "wg", "zt", "nebula", "utun", "tun")
		addrs, err := addrsOf(i)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ip, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ip.IP)
			addr = addr.Unmap()
			if !ok || seen[addr] || addr.IsLoopback() || addr.IsLinkLocalUnicast() || !IsPrivateAddr(addr) {
				continue
			}
			seen[addr] = true
			n := Network{net.JoinHostPort(addr.String(), strconv.Itoa(DefaultPort)), i.Name, vpn || cgnatPrefix.Contains(addr)}
			group := 2
			if n.VPN {
				group = 0
			} else if addr == preferred {
				group = 1
			}
			if addr.Is6() {
				group += 3
			}
			groups[group] = append(groups[group], n)
		}
	}
	list := slices.Concat(groups[:]...)
	if len(list) == 0 {
		return nil, errors.New("connect to a private network and run sq invite again")
	}
	return list, nil
}

const MaxAddresses = 4

func (s HubState) Addresses() []string {
	if s.Listen == "" {
		return nil
	}
	return append([]string{s.Listen}, s.Alternates...)
}
func (s *Store) SetAddresses(addresses []string, public bool) error {
	if len(addresses) > MaxAddresses {
		return errors.New("choose at most four addresses with sq hub listen")
	}
	var normalized []string
	anyPublic := false
	for _, a := range addresses {
		addr, p, err := ValidateListen(a, public, true)
		if err != nil {
			return err
		}
		if slices.Contains(normalized, addr) {
			return errors.New("choose distinct addresses with sq hub listen")
		}
		normalized = append(normalized, addr)
		anyPublic = anyPublic || p
	}
	return s.update(func(state *HubState) error {
		if len(state.Workers) > 0 && !slices.Equal(state.Addresses(), normalized) {
			for i := range state.Workers {
				state.Workers[i].NeedsAddress = true
			}
		}
		state.Listen, state.Alternates, state.Public = "", nil, anyPublic
		if len(normalized) > 0 {
			state.Listen, state.Alternates = normalized[0], normalized[1:]
		}
		return nil
	})
}
