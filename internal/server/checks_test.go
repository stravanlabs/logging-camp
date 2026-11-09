package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/store"
)

func TestUptimeChecks(t *testing.T) {
	var failing atomic.Bool
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing.Load() {
			http.Error(w, "oops", http.StatusInternalServerError)
			return
		}
		w.Write([]byte("all systems go"))
	}))
	defer site.Close()
	db, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	go func() {
		for {
			c, err := db.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()

	srv, st := newTestServer(t, Config{})
	h := srv.Handler()
	for _, body := range []string{
		`{"name":"Shop","url":"` + site.URL + `/health","every":30,"contains":"systems go"}`,
		`{"name":"DB","url":"tcp://` + db.Addr().String() + `"}`,
	} {
		if rec := do(t, h, "POST", "/api/v1/checks", strings.NewReader(body), jsonHdr); rec.Code != 201 {
			t.Fatalf("add %s = %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, bad := range []string{
		`{"name":"x","url":"example.com"}`,
		`{"name":"x","url":"tcp://db"}`,
		`{"name":"x","url":"tcp://db:5432","expect":200}`,
		`{"name":"x","url":"https://example.com","every":5}`,
		`{"name":"Shop","url":"https://example.com"}`,
	} {
		if rec := do(t, h, "POST", "/api/v1/checks", strings.NewReader(bad), jsonHdr); rec.Code != 400 {
			t.Errorf("%s = %d %s", bad, rec.Code, rec.Body)
		}
	}

	var sent []string
	a := srv.alerter
	a.notify = func(n Notice) { sent = append(sent, n.Text) }
	ctx := context.Background()
	slots := make(chan struct{}, 4)
	t0 := srv.now()
	// runAt runs the checks due at a time, and waits for them.
	runAt := func(c *Checker, sec int) {
		t.Helper()
		at := t0.Add(time.Duration(sec) * time.Second)
		c.now = func() time.Time { return at }
		c.tick(ctx, slots)
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			c.mu.Lock()
			busy := false
			for _, s := range c.state {
				busy = busy || s.running
			}
			c.mu.Unlock()
			if !busy {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("checks still running")
			}
		}
		a.Eval(at)
	}

	runAt(srv.checker, 0)
	failing.Store(true)
	runAt(srv.checker, 30) // one failure is not enough
	if len(sent) != 0 {
		t.Fatalf("fired after one failure: %q", sent)
	}
	runAt(srv.checker, 45) // not due yet
	runAt(srv.checker, 60)
	if len(sent) != 1 || !strings.Contains(sent[0], "*Check failing* on Shop: got 500 Internal Server Error, 2 failures in a row ("+site.URL+"/health)") {
		t.Fatalf("sent = %q", sent)
	}

	var list struct {
		Step   int64
		Checks []checkRow
	}
	srv.now = func() time.Time { return t0.Add(61 * time.Second) }
	json.Unmarshal(do(t, h, "GET", "/api/v1/checks?range=1h", nil, nil).Body.Bytes(), &list)
	if list.Step != 60 || len(list.Checks) != 2 || list.Checks[0].Name != "DB" {
		t.Fatalf("checks = %+v", list)
	}
	dbRow, shop := list.Checks[0], list.Checks[1]
	if *dbRow.Uptime != 100 || dbRow.Every != 60 || !dbRow.Last.OK {
		t.Errorf("db = %+v", dbRow)
	}
	if u := *shop.Uptime; u < 33 || u > 34 || shop.Last.OK || shop.Last.Code != 500 || len(shop.Buckets) != checkBuckets {
		t.Errorf("shop = %+v, last %+v", shop, shop.Last)
	}

	// After a restart the alert holds until the check runs again. The
	// failures before the restart still count, so one more failure keeps it
	// firing, and a pass resolves it.
	srv.checker = NewChecker(st, quiet, true)
	a = NewAlerter(AlertConfig{HostDownAfter: time.Hour}, "", st, nil, quiet)
	a.notify = func(n Notice) { sent = append(sent, n.Text) }
	a.checks = srv.checker.Statuses
	a.Eval(t0.Add(70 * time.Second))
	runAt(srv.checker, 90)
	if act := a.Active(); len(act) != 1 || act[0].Rule != checkFailingRule || len(sent) != 1 {
		t.Fatalf("after restart: %+v, sent %q", act, sent)
	}
	failing.Store(false)
	runAt(srv.checker, 120)
	if len(a.Active()) != 0 || len(sent) != 2 || !strings.Contains(sent[1], "*Check failing* resolved on Shop") {
		t.Errorf("after recovery: %+v, sent %q", a.Active(), sent)
	}

	// A certificate close to its end fires its own alert.
	now := t0.Unix()
	a.checks = func() ([]CheckStatus, error) {
		return []CheckStatus{{Check: store.Check{ID: 99, Name: "Site", URL: "https://site.example"},
			Last: store.CheckResult{Ts: now, OK: true, CertExpires: now + 5*86400 + 60}}}, nil
	}
	a.Eval(t0)
	if last := sent[len(sent)-1]; !strings.Contains(last, "*Certificate expiring* on Site: the certificate for https://site.example ends in 5 days") {
		t.Errorf("cert alert = %q", last)
	}

	if rec := do(t, h, "DELETE", "/api/v1/checks/1", nil, nil); rec.Code != 204 {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := do(t, h, "PUT", "/api/v1/checks/1", strings.NewReader(`{"name":"Shop","url":"https://x.example"}`), jsonHdr); rec.Code != 404 {
		t.Errorf("update deleted = %d", rec.Code)
	}
}

func TestCheckRun(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "loggingcamp-uptime" {
			w.WriteHeader(http.StatusTeapot)
		}
		w.Write([]byte("hello"))
	}))
	defer site.Close()
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := closed.Addr().String()
	closed.Close()

	c := NewChecker(nil, quiet, true)
	for _, tc := range []struct {
		check store.Check
		err   string
	}{
		{store.Check{URL: site.URL, Every: 60}, ""},
		{store.Check{URL: site.URL, Every: 60, Expect: 201}, "got 200 OK, expected 201"},
		{store.Check{URL: site.URL, Every: 60, Contains: "goodbye"}, `the response doesn't contain "goodbye"`},
		{store.Check{URL: "tcp://" + addr, Every: 60}, "connection refused"},
	} {
		r := c.run(context.Background(), tc.check)
		if r.OK != (tc.err == "") || r.Error != tc.err || r.Ms <= 0 {
			t.Errorf("%+v: got %+v", tc.check, r)
		}
	}
}

func TestCheckBlockedAddresses(t *testing.T) {
	for _, tc := range []struct {
		addr          string
		open, private bool // allowed with checks.private on, and with it off
	}{
		{"8.8.8.8", true, true},
		{"2606:4700::1111", true, true},
		{"127.0.0.1", true, false},
		{"::1", true, false},
		{"10.1.2.3", true, false},
		{"192.168.1.1", true, false},
		{"100.64.0.1", true, false},
		{"fd12::1", true, false},
		{"169.254.169.254", false, false},
		{"::ffff:169.254.169.254", false, false},
		{"64:ff9b::a9fe:a9fe", false, false},
		{"fe80::1", false, false},
		{"100.100.100.200", false, false},
		{"fd00:ec2::254", false, false},
		{"0.0.0.0", false, false},
		{"::", false, false},
		{"224.0.0.1", false, false},
	} {
		ip := netip.MustParseAddr(tc.addr)
		if got := blockedAddr(ip, true) == ""; got != tc.open {
			t.Errorf("%s with private on: allowed=%v, want %v", tc.addr, got, tc.open)
		}
		if got := blockedAddr(ip, false) == ""; got != tc.private {
			t.Errorf("%s with private off: allowed=%v, want %v", tc.addr, got, tc.private)
		}
	}
}

func TestCheckRunBlocksMetadata(t *testing.T) {
	// The dialer refuses before connecting, so nothing leaves this machine.
	c := NewChecker(nil, quiet, true)
	for _, url := range []string{"http://169.254.169.254/latest/meta-data/", "tcp://169.254.169.254:80"} {
		if r := c.run(context.Background(), store.Check{URL: url, Every: 60}); r.OK || !strings.Contains(r.Error, "blocked 169.254.169.254") {
			t.Errorf("%s: %+v, want blocked", url, r)
		}
	}

	// A redirect can't bounce a check onto a blocked address either.
	bounce := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer bounce.Close()
	if r := c.run(context.Background(), store.Check{URL: bounce.URL, Every: 60}); r.OK || !strings.Contains(r.Error, "blocked 169.254.169.254") {
		t.Errorf("redirect: %+v, want blocked", r)
	}

	// With checks.private off, loopback is blocked too.
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer site.Close()
	closed := NewChecker(nil, quiet, false)
	if r := closed.run(context.Background(), store.Check{URL: site.URL, Every: 60}); r.OK || !strings.Contains(r.Error, "checks.private is off") {
		t.Errorf("private off: %+v, want blocked", r)
	}
	if r := c.run(context.Background(), store.Check{URL: site.URL, Every: 60}); !r.OK {
		t.Errorf("private on: %+v, want OK", r)
	}
}
