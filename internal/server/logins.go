package server

import (
	"net"
	"net/http"
	"net/netip"
	"sync"
	"time"
)

// Failed dashboard logins allowed from one address before it has to wait,
// and the wait for each try after that.
const (
	loginBurst  = 10
	loginRefill = 6 * time.Second
	// The most addresses tracked at once, so a flood of addresses can't
	// fill memory. Past it, new addresses aren't slowed down.
	maxLoginAddrs = 10_000
)

// loginLimiter slows down password guessing. Each address may fail the
// dashboard login loginBurst times, then gets one more try every
// loginRefill. While an address waits, its requests are refused without
// checking the password, so a guess can't be confirmed early.
//
// Behind a proxy every request comes from the proxy's address, so an
// attack slows down logins for everyone. That's the cost of not trusting
// X-Forwarded-For, which anyone can set.
type loginLimiter struct {
	mu    sync.Mutex
	addrs map[netip.Addr]*loginBucket
}

type loginBucket struct {
	tries float64 // tries left
	at    time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{addrs: map[netip.Addr]*loginBucket{}}
}

// refill adds the tries earned since the bucket was last touched.
func (b *loginBucket) refill(now time.Time) {
	b.tries = min(loginBurst, b.tries+float64(now.Sub(b.at))/float64(loginRefill))
	b.at = now
}

// wait reports how long an address must wait before its next try; zero
// means it may try now.
func (l *loginLimiter) wait(addr netip.Addr, now time.Time) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.addrs[addr]
	if b == nil {
		return 0
	}
	b.refill(now)
	if b.tries >= 1 {
		return 0
	}
	return time.Duration((1 - b.tries) * float64(loginRefill))
}

// fail uses up one try for an address.
func (l *loginLimiter) fail(addr netip.Addr, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.addrs[addr]
	if b == nil {
		if len(l.addrs) >= maxLoginAddrs {
			l.forgetIdle(now)
			if len(l.addrs) >= maxLoginAddrs {
				return
			}
		}
		b = &loginBucket{tries: loginBurst, at: now}
		l.addrs[addr] = b
	}
	b.refill(now)
	b.tries = max(0, b.tries-1)
}

// forgetIdle drops addresses that have earned back all their tries.
func (l *loginLimiter) forgetIdle(now time.Time) {
	for a, b := range l.addrs {
		if b.refill(now); b.tries >= loginBurst {
			delete(l.addrs, a)
		}
	}
}

// clientAddr is the address a request came from. IPv6 addresses count per
// /64 network, since one machine usually holds a whole /64.
func clientAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	a = a.Unmap().WithZone("")
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return a
}
