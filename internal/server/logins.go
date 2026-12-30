package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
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
// Two things keep it from locking out the real user. A browser that has
// signed in carries a cookie that skips the wait (see signedInCookie).
// And behind a proxy listed in trusted_proxies, each visitor's own address
// counts, not the proxy's.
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

// signedInCookie marks a browser that has signed in. It lets that browser
// skip the wait, so someone guessing passwords from the same address, or
// through the same proxy, can't lock it out. It still has to send the
// right password; the cookie only skips the wait. That's also why it can
// be SameSite=Lax: a link from an alert in Slack still brings it along.
const signedInCookie = "loggingcamp_signed_in"

// signedInToken is the cookie's value: a MAC of the login under a key made
// at startup. A restart or a new password makes old cookies stop working.
func signedInToken(user, pass string) string {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err) // crypto/rand doesn't fail on supported systems
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(user))
	m.Write([]byte{0})
	m.Write([]byte(pass))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// signedIn reports whether the request carries the signed-in cookie.
func (s *Server) signedIn(r *http.Request) bool {
	c, err := r.Cookie(signedInCookie)
	return err == nil && s.signedInToken != "" && subtle.ConstantTimeCompare([]byte(c.Value), []byte(s.signedInToken)) == 1
}

func (s *Server) setSignedIn(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: signedInCookie, Value: s.signedInToken, Path: "/",
		MaxAge: 30 * 24 * 60 * 60, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil,
	})
}

// parseProxies reads trusted_proxies: addresses such as 10.0.0.2, or
// networks such as 10.0.0.0/8.
func parseProxies(list []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("trusted_proxies: %q is not an address or a network such as 10.0.0.0/8", s)
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

func (s *Server) trusted(a netip.Addr) bool {
	for _, p := range s.proxies {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// clientAddr is the address a request came from. When it came through a
// proxy in trusted_proxies, that's the nearest address in X-Forwarded-For
// that isn't one of those proxies. Entries further left could be made up
// by the visitor, so they're never used. IPv6 addresses count per /64
// network, since one machine usually holds a whole /64.
func (s *Server) clientAddr(r *http.Request) netip.Addr {
	a := parseAddr(r.RemoteAddr)
	if a.IsValid() && s.trusted(a) {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		for i := len(hops) - 1; i >= 0; i-- {
			h := parseAddr(strings.TrimSpace(hops[i]))
			if !h.IsValid() {
				break
			}
			a = h
			if !s.trusted(h) {
				break
			}
		}
	}
	if a.Is6() {
		if p, err := a.Prefix(64); err == nil {
			return p.Addr()
		}
	}
	return a
}

// parseAddr reads an address with or without a port.
func parseAddr(s string) netip.Addr {
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap().WithZone("")
}

// warnUntrustedProxy logs once when wrong logins arrive through a proxy that
// isn't in trusted_proxies, since every visitor then shares its wait.
func (s *Server) warnUntrustedProxy(r *http.Request) {
	if r.Header.Get("X-Forwarded-For") == "" || s.trusted(parseAddr(r.RemoteAddr)) {
		return
	}
	s.proxyWarning.Do(func() {
		s.log.Warn("wrong logins are arriving through a proxy that isn't in trusted_proxies, so everyone behind it shares one wait. "+
			"Add the proxy's address to trusted_proxies", "proxy", parseAddr(r.RemoteAddr).String())
	})
}
