package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/stravan-labs/logging-camp/internal/store"
)

// Uptime checks run from the server: an HTTP(S) GET, or a TCP connect for
// tcp://host:port. Two failures in a row fire the built-in Check failing
// alert, and an HTTPS certificate near its end fires Certificate expiring.

const (
	checkFailingRule = "Check failing"
	certRule         = "Certificate expiring"
	checkFailsToFire = 2  // one failure is often a blip
	certWarnDays     = 14 // time to renew before it ends
	checkTimeout     = 10 * time.Second
)

// Checker runs each check on its schedule and remembers how it went.
type Checker struct {
	store  *store.Store
	log    *slog.Logger
	now    func() time.Time
	client *http.Client
	dialer *net.Dialer

	mu    sync.Mutex
	state map[int64]*checkState
}

type checkState struct {
	sig     string // what it checks; a change starts it over
	ran     time.Time
	running bool
	last    store.CheckResult
	fails   int // failures in a row
}

// CheckStatus is a check and how its recent runs went.
type CheckStatus struct {
	store.Check
	Last  store.CheckResult // zero until it has run since the server started
	Fails int
}

// NewChecker makes a Checker. allowPrivate lets checks reach private and
// loopback addresses, such as tcp://db:5432; a hosted service turns it off.
func NewChecker(st *store.Store, log *slog.Logger, allowPrivate bool) *Checker {
	dialer := checkDialer(allowPrivate)
	return &Checker{
		store: st, log: log, now: time.Now, state: map[int64]*checkState{},
		dialer: dialer,
		client: &http.Client{Transport: &http.Transport{
			// No proxy: a proxy would connect for us, out of checkDialer's sight.
			DialContext:         dialer.DialContext,
			DisableKeepAlives:   true, // each run makes a fresh connection, as a visitor would
			TLSHandshakeTimeout: checkTimeout,
		}},
	}
}

// checkDialer refuses addresses that checks must not reach. It looks at the
// address after DNS lookup, on every connection, so redirects and DNS
// tricks can't get around it.
func checkDialer(allowPrivate bool) *net.Dialer {
	return &net.Dialer{Control: func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("blocked %s, because it isn't an IP address", host)
		}
		if why := blockedAddr(ip, allowPrivate); why != "" {
			return fmt.Errorf("blocked %s, because it's %s", ip.Unmap(), why)
		}
		return nil
	}}
}

var (
	// Cloud metadata services hand out credentials. Most sit on link-local
	// 169.254.169.254, which blockedAddr covers; these don't.
	metadataAddrs = []netip.Addr{
		netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud
		netip.MustParseAddr("fd00:ec2::254"),   // AWS over IPv6
	}
	sharedAddrs = netip.MustParsePrefix("100.64.0.0/10") // carrier-grade NAT
	nat64Addrs  = netip.MustParsePrefix("64:ff9b::/96")  // IPv4 inside IPv6
)

// blockedAddr says why checks may not reach ip, or "" when they may.
func blockedAddr(ip netip.Addr, allowPrivate bool) string {
	ip = ip.Unmap()
	if nat64Addrs.Contains(ip) {
		b := ip.As16()
		ip = netip.AddrFrom4([4]byte(b[12:]))
	}
	switch {
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return "a link-local address, which is where cloud metadata services live"
	case slices.Contains(metadataAddrs, ip):
		return "a cloud metadata service"
	case ip.IsUnspecified() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast():
		return "not the address of a single host"
	case !allowPrivate && (ip.IsLoopback() || ip.IsPrivate() || sharedAddrs.Contains(ip)):
		return "a private address, and checks.private is off"
	}
	return ""
}

func signature(c store.Check) string {
	return fmt.Sprintf("%s\x00%d\x00%d\x00%s", c.URL, c.Every, c.Expect, c.Contains)
}

func (c *Checker) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	slots := make(chan struct{}, 16) // checks running at once
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			safely(c.log, "uptime checks", func() { c.tick(ctx, slots) })
		}
	}
}

// tick starts the checks that are due.
func (c *Checker) tick(ctx context.Context, slots chan struct{}) {
	checks, err := c.store.Checks()
	if err != nil {
		c.log.Error("uptime checks", "err", err)
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	keep := map[int64]bool{}
	for _, ch := range checks {
		keep[ch.ID] = true
		st := c.state[ch.ID]
		switch sig := signature(ch); {
		case st == nil:
			st = c.resume(ch, sig)
			c.state[ch.ID] = st
		case st.sig != sig:
			st = &checkState{sig: sig} // edited: its old runs say nothing now
			c.state[ch.ID] = st
		}
		if st.running || now.Sub(st.ran) < time.Duration(ch.Every)*time.Second {
			continue
		}
		st.running, st.ran = true, now
		go func() {
			slots <- struct{}{}
			var r store.CheckResult
			safely(c.log, "uptime check "+ch.Name, func() { r = c.run(ctx, ch) })
			if r.Ts == 0 {
				r = store.CheckResult{Ts: c.now().Unix(), Error: "the check crashed; see the server log"}
			}
			<-slots
			c.mu.Lock()
			current := c.state[ch.ID] == st // not edited or deleted meanwhile
			st.running, st.last = false, r
			if r.OK {
				st.fails = 0
			} else {
				st.fails++
			}
			c.mu.Unlock()
			if current && ctx.Err() == nil {
				if err := c.store.AddCheckResult(ch.ID, r); err != nil {
					c.log.Error("uptime check result", "check", ch.Name, "err", err)
				}
			}
		}()
	}
	for id := range c.state {
		if !keep[id] {
			delete(c.state, id)
		}
	}
}

// resume picks up a check's last runs from before the server started, so
// a restart doesn't reset its failures in a row and resolve its alert.
func (c *Checker) resume(ch store.Check, sig string) *checkState {
	st := &checkState{sig: sig}
	recent, err := c.store.RecentCheckResults(ch.ID, checkFailsToFire)
	if err != nil {
		c.log.Error("uptime check history", "check", ch.Name, "err", err)
	}
	for i, r := range recent {
		if i == 0 {
			st.last = r
		}
		if r.OK {
			break
		}
		st.fails++
	}
	return st
}

// run checks once.
func (c *Checker) run(ctx context.Context, ch store.Check) store.CheckResult {
	ctx, cancel := context.WithTimeout(ctx, min(checkTimeout, time.Duration(ch.Every)*time.Second))
	defer cancel()
	r := store.CheckResult{Ts: c.now().Unix()}
	start := time.Now()
	took := func() float64 { return float64(time.Since(start).Microseconds()) / 1000 }

	u, err := url.Parse(ch.URL)
	if err != nil {
		r.Error = "bad URL"
		return r
	}
	if u.Scheme == "tcp" {
		conn, err := c.dialer.DialContext(ctx, "tcp", u.Host)
		r.Ms = took()
		if err != nil {
			r.Error = checkError(err)
			return r
		}
		conn.Close()
		r.OK = true
		return r
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ch.URL, nil)
	if err != nil {
		r.Error = "bad URL"
		return r
	}
	req.Header.Set("User-Agent", "loggingcamp-uptime")
	resp, err := c.client.Do(req)
	r.Ms = took()
	if err != nil {
		r.Error = checkError(err)
		return r
	}
	defer resp.Body.Close()
	r.Code = resp.StatusCode
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		r.CertExpires = resp.TLS.PeerCertificates[0].NotAfter.Unix()
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case ch.Expect != 0 && resp.StatusCode != ch.Expect:
		r.Error = fmt.Sprintf("got %s, expected %d", resp.Status, ch.Expect)
	case ch.Expect == 0 && resp.StatusCode >= 400:
		r.Error = "got " + resp.Status
	case ch.Contains != "" && err != nil:
		r.Error = checkError(err)
	case ch.Contains != "" && !bytes.Contains(body, []byte(ch.Contains)):
		r.Error = fmt.Sprintf("the response doesn't contain %q", ch.Contains)
	default:
		r.OK = true
	}
	return r
}

// checkError says why a check failed in a few words.
func checkError(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err // without "Get <url>:"
	}
	var dns *net.DNSError
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return "timed out"
	case errors.As(err, &dns):
		return "no such host: " + dns.Name
	}
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && strings.HasPrefix(msg, "dial ") {
		msg = msg[i+2:] // "connection refused" rather than "dial tcp 10.0.0.1:443: connect: ..."
	}
	return msg
}

// Statuses lists every check with its recent runs, for alerting.
func (c *Checker) Statuses() ([]CheckStatus, error) {
	checks, err := c.store.Checks()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]CheckStatus, len(checks))
	for i, ch := range checks {
		out[i].Check = ch
		if st := c.state[ch.ID]; st != nil && st.sig == signature(ch) {
			out[i].Last, out[i].Fails = st.last, st.fails
		}
	}
	return out, nil
}

// evalChecks steps the built-in check alerts. A check that hasn't run
// since the server started holds its alerts as they were.
func (a *Alerter) evalChecks(nowTs int64, seen map[string]bool) {
	if a.checks == nil {
		return
	}
	list, err := a.checks()
	if err != nil {
		a.log.Error("uptime checks", "err", err)
		for key, st := range a.states {
			if st.Kind == "check" {
				seen[key] = true
			}
		}
		return
	}
	for _, cs := range list {
		id := strconv.FormatInt(cs.ID, 10)
		failKey, certKey := checkFailingRule+"\x00"+id, certRule+"\x00"+id
		seen[failKey], seen[certKey] = true, true
		if cs.Last.Ts == 0 {
			continue
		}
		base := AlertStatus{Host: cs.Name, Kind: "check", Target: cs.URL, Link: "#/uptime"}
		fail := base
		fail.Rule, fail.Value, fail.Threshold, fail.Error = checkFailingRule, float64(cs.Fails), checkFailsToFire, cs.Last.Error
		a.step(failKey, cs.Fails >= checkFailsToFire, 0, nowTs, fail)
		// Without a certificate from this run, as when the site is down,
		// say nothing new about it.
		if exp := cs.Last.CertExpires; exp > 0 || cs.Last.OK {
			cert := base
			cert.Rule, cert.Value, cert.Threshold = certRule, float64(exp-nowTs)/86400, certWarnDays
			a.step(certKey, exp > 0 && cert.Value < certWarnDays, 0, nowTs, cert)
		}
	}
}

func (a *Alerter) checkMessage(s AlertStatus, firing bool, nowTs int64) string {
	var b strings.Builder
	switch {
	case !firing:
		fmt.Fprintf(&b, ":white_check_mark: *%s* resolved on %s after %s", s.Rule, s.Host, time.Duration(nowTs-s.Since)*time.Second)
	case s.Rule == certRule:
		fmt.Fprintf(&b, ":rotating_light: *%s* on %s: the certificate for %s ends in %s", s.Rule, s.Host, s.Target, plural(int(s.Value), "day"))
	default:
		fmt.Fprintf(&b, ":rotating_light: *%s* on %s: %s, %s in a row (%s)", s.Rule, s.Host, s.Error, plural(int(s.Value), "failure"), s.Target)
	}
	if a.publicURL != "" {
		fmt.Fprintf(&b, " <%s/%s|open>", a.publicURL, s.Link)
	}
	return b.String()
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}

// checkRow is a check and how it did over the range asked for.
type checkRow struct {
	store.Check
	Last    *store.CheckResult  `json:"last"`
	Uptime  *float64            `json:"uptime"` // percent of runs that passed; null without runs
	AvgMs   *float64            `json:"avg_ms"`
	Buckets []store.CheckBucket `json:"buckets"`
}

// checkBuckets is how many bars a check's history is drawn with.
const checkBuckets = 60

// handleChecks lists every check with its runs over range=24h, in 60
// buckets.
func (s *Server) handleChecks(w http.ResponseWriter, r *http.Request) {
	d := 24 * time.Hour
	if rng := r.URL.Query().Get("range"); rng != "" {
		var err error
		if d, err = time.ParseDuration(rng); err != nil || d < time.Minute || d > 31*24*time.Hour {
			writeError(w, http.StatusBadRequest, "range must be a duration from 1m to 744h, like 24h")
			return
		}
	}
	step := max(60, (int64(d.Seconds())+checkBuckets-1)/checkBuckets/60*60)
	end := (s.now().Unix()/step + 1) * step // the last bucket is the one in progress
	from := end - step*checkBuckets
	hist, err := s.store.CheckHistories(from, end, step)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	checks, err := s.store.Checks()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows := make([]checkRow, len(checks))
	for i, c := range checks {
		row := checkRow{Check: c, Buckets: make([]store.CheckBucket, checkBuckets)}
		if h := hist[c.ID]; h != nil {
			row.Last, row.Buckets = h.Last, h.Buckets
		}
		var up, all int
		var ms float64
		for _, b := range row.Buckets {
			up, all, ms = up+b.Up, all+b.Up+b.Down, ms+b.Ms*float64(b.Up+b.Down)
		}
		if all > 0 {
			pct, avg := float64(up)/float64(all)*100, ms/float64(all)
			row.Uptime, row.AvgMs = &pct, &avg
		}
		rows[i] = row
	}
	writeJSON(w, http.StatusOK, map[string]any{"from": from, "step": step, "checks": rows})
}

// handleSaveCheck adds a check, or with an id in the path, changes one:
// {"name": "Shop", "url": "https://shop.example/health", "every": 60}.
func (s *Server) handleSaveCheck(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	var c store.Check
	if !decodeJSON(w, r, &c) {
		return
	}
	c.ID, c.Created = 0, s.now().Unix()
	if raw := r.PathValue("id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusNotFound, "no such check")
			return
		}
		c.ID = id
	}
	if c.Every == 0 {
		c.Every = 60
	}
	saved, err := s.store.SaveCheck(c)
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrInvalid.Error()+": "))
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such check")
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case c.ID == 0:
		writeJSON(w, http.StatusCreated, saved)
	default:
		writeJSON(w, http.StatusOK, saved)
	}
}

func (s *Server) handleDeleteCheck(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.store.DeleteCheck(id)
	}
	if errors.Is(err, store.ErrNotFound) || id <= 0 {
		writeError(w, http.StatusNotFound, "no such check")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
