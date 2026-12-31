package pool

import (
	"net/netip"
	"sync"
	"time"
)

const (
	maxTrackedIPs   = 1024
	maxPerIPPreAuth = 2
)

// rateKey groups IPv6 clients by /64 prefix so one subnet cannot bypass per-address limits.
func rateKey(ip string) string {
	if ip == "" {
		return ""
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap()
	if addr.Is6() {
		return netip.PrefixFrom(addr, 64).Masked().String()
	}
	return addr.String()
}

// failureLimiter caps failed join attempts per source address (IPv6 /64) within rateWindow.
type failureLimiter struct {
	mu    sync.Mutex
	perIP map[string][]time.Time
}

func (l *failureLimiter) allowed(ip string, now time.Time) bool {
	key := rateKey(ip)
	if key == "" {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perIP == nil {
		return true
	}
	times, ok := l.perIP[key]
	if !ok {
		return true
	}
	kept := recent(times, now)
	if len(kept) == 0 {
		delete(l.perIP, key)
		return true
	}
	l.perIP[key] = kept
	return len(kept) < maxPerIPFailures
}

func (l *failureLimiter) recordFailure(ip string, now time.Time) {
	key := rateKey(ip)
	if key == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perIP == nil {
		l.perIP = map[string][]time.Time{}
	}
	if times, ok := l.perIP[key]; ok {
		kept := append(recent(times, now), now)
		if len(kept) > maxPerIPFailures {
			kept = kept[len(kept)-maxPerIPFailures:]
		}
		l.perIP[key] = kept
		return
	}
	if len(l.perIP) >= maxTrackedIPs {
		l.pruneOrEvict(now)
	}
	l.perIP[key] = []time.Time{now}
}

func (l *failureLimiter) pruneOrEvict(now time.Time) {
	for k, times := range l.perIP {
		kept := recent(times, now)
		if len(kept) == 0 {
			delete(l.perIP, k)
		} else {
			l.perIP[k] = kept
		}
	}
	for len(l.perIP) >= maxTrackedIPs {
		var oldestIP string
		var oldestTime time.Time
		for k, times := range l.perIP {
			last := latestTime(times)
			if oldestIP == "" || last.Before(oldestTime) {
				oldestIP = k
				oldestTime = last
			}
		}
		delete(l.perIP, oldestIP)
	}
}

func latestTime(times []time.Time) time.Time {
	var best time.Time
	for _, t := range times {
		if t.After(best) {
			best = t
		}
	}
	return best
}

func recent(times []time.Time, now time.Time) []time.Time {
	cutoff := now.Add(-rateWindow)
	var kept []time.Time
	for _, t := range times {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}

// preAuthLimiter caps concurrent unauthenticated handshakes globally and per source address (/64).
type preAuthLimiter struct {
	mu     sync.Mutex
	total  int
	perIP  map[string]int
	maxAll int
	maxIP  int
}

func newPreAuthLimiter(maxAll, maxIP int) *preAuthLimiter {
	return &preAuthLimiter{perIP: map[string]int{}, maxAll: maxAll, maxIP: maxIP}
}

func (p *preAuthLimiter) acquire(ip string) bool {
	key := rateKey(ip)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.total >= p.maxAll {
		return false
	}
	if key != "" && p.perIP[key] >= p.maxIP {
		return false
	}
	p.total++
	if key != "" {
		p.perIP[key]++
	}
	return true
}

func (p *preAuthLimiter) release(ip string) {
	key := rateKey(ip)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.total > 0 {
		p.total--
	}
	if key == "" {
		return
	}
	if n := p.perIP[key]; n <= 1 {
		delete(p.perIP, key)
	} else {
		p.perIP[key] = n - 1
	}
}
