package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/license"
)

type licenseAnswer struct {
	Active  bool     `json:"active"`
	Name    string   `json:"name"`
	Problem string   `json:"problem"`
	Hosts   int      `json:"hosts"`
	Free    int      `json:"free_hosts"`
	Refused []string `json:"refused"`
}

func agentSends(t *testing.T, srv *Server, host string) int {
	t.Helper()
	body := fmt.Sprintf(`{"host":%q,"meta":{"agent_version":"v1"},"points":[{"metric":"load.1","value":1}]}`, host)
	return do(t, srv.Handler(), "POST", "/api/v1/ingest", strings.NewReader(body), map[string]string{"Authorization": "Bearer secret"}).Code
}

func sendsLogs(t *testing.T, srv *Server, host, userAgent string) int {
	t.Helper()
	body := fmt.Sprintf(`{"host":%q,"lines":[{"message":"hello"}]}`, host)
	return do(t, srv.Handler(), "POST", "/api/v1/logs", strings.NewReader(body), map[string]string{"Authorization": "Bearer secret", "User-Agent": userAgent}).Code
}

func licenseOf(t *testing.T, srv *Server) licenseAnswer {
	t.Helper()
	var a licenseAnswer
	rec := do(t, srv.Handler(), "GET", "/api/v1/license", nil, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &a); err != nil || rec.Code != 200 {
		t.Fatalf("license = %d %s", rec.Code, rec.Body)
	}
	return a
}

func TestFreeHostLimit(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	now := time.Now()
	srv.now = func() time.Time { return now }
	for i := range license.FreeHosts {
		if code := agentSends(t, srv, fmt.Sprintf("web-%d", i)); code != 200 {
			t.Fatalf("host %d = %d, want 200", i, code)
		}
	}
	if a := licenseOf(t, srv); a.Active || a.Hosts != license.FreeHosts || a.Free != license.FreeHosts || len(a.Refused) != 0 || a.Problem != "" {
		t.Errorf("at the limit: %+v", a)
	}

	// One more machine is refused, metrics and logs alike.
	if code := agentSends(t, srv, "web-9"); code != 402 {
		t.Errorf("one host too many = %d, want 402", code)
	}
	if code := sendsLogs(t, srv, "web-9", "loggingcamp-agent/v1"); code != 402 {
		t.Errorf("its logs = %d, want 402", code)
	}
	if a := licenseOf(t, srv); !slices.Equal(a.Refused, []string{"web-9"}) {
		t.Errorf("refused = %v, want web-9", a.Refused)
	}
	// The others carry on, and apps and scripts aren't counted.
	if code := agentSends(t, srv, "web-0"); code != 200 {
		t.Errorf("known host = %d", code)
	}
	if code := sendsLogs(t, srv, "web-0", "loggingcamp-agent/v1"); code != 200 {
		t.Errorf("known host's logs = %d", code)
	}
	if code := sendsLogs(t, srv, "my-app", "curl/8"); code != 200 {
		t.Errorf("an app's logs = %d", code)
	}
	if rec := do(t, srv.Handler(), "POST", "/api/v1/ingest", strings.NewReader(`{"host":"my-app","points":[{"metric":"orders","value":1}]}`),
		map[string]string{"Authorization": "Bearer secret"}); rec.Code != 200 {
		t.Errorf("an app's metrics = %d", rec.Code)
	}

	// Removing a host makes room, and the refusal leaves the list.
	if rec := do(t, srv.Handler(), "DELETE", "/api/v1/hosts/web-1", nil, nil); rec.Code != 204 {
		t.Fatalf("delete = %d", rec.Code)
	}
	if code := agentSends(t, srv, "web-9"); code != 200 {
		t.Errorf("after making room = %d", code)
	}
	if a := licenseOf(t, srv); len(a.Refused) != 0 {
		t.Errorf("refused after making room = %v", a.Refused)
	}
	// A refused machine that stops trying is forgotten.
	agentSends(t, srv, "web-10")
	now = now.Add(refusedFor + time.Second)
	if a := licenseOf(t, srv); len(a.Refused) != 0 {
		t.Errorf("refused after it stopped trying = %v", a.Refused)
	}
}

var acme = license.License{ID: "1", Name: "Acme", Kind: license.Company, Issued: "2026-01-01", UpdatesUntil: "2027-01-01"}

// withLicense gives a test server a license as New would.
func withLicense(srv *Server, released string) {
	srv.setLicense(licenseFor(acme, released))
}

func TestLicenseLiftsTheLimit(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	withLicense(srv, "2026-06-01")
	for i := range 12 {
		if code := agentSends(t, srv, fmt.Sprintf("web-%d", i)); code != 200 {
			t.Fatalf("host %d = %d, want 200", i, code)
		}
	}
	if a := licenseOf(t, srv); !a.Active || a.Name != "Acme" || a.Hosts != 12 || a.Problem != "" {
		t.Errorf("license = %+v", a)
	}

	// Upgrading past the license's last day keeps the 12, but adds no more.
	withLicense(srv, "2027-01-02")
	for i := range 12 {
		if code := agentSends(t, srv, fmt.Sprintf("web-%d", i)); code != 200 {
			t.Errorf("known host %d = %d after the license ended", i, code)
		}
	}
	if code := agentSends(t, srv, "web-new"); code != 402 {
		t.Errorf("new host after the license ended = %d, want 402", code)
	}
	if a := licenseOf(t, srv); a.Active || !strings.Contains(a.Problem, "2027-01-01") {
		t.Errorf("license = %+v", a)
	}
}

func TestBadLicenseKeyDoesntStopTheServer(t *testing.T) {
	srv, _ := newTestServer(t, Config{LicenseKey: "lc1.typo"})
	if a := licenseOf(t, srv); a.Active || a.Problem == "" {
		t.Errorf("license = %+v", a)
	}
	if code := agentSends(t, srv, "web-1"); code != 200 {
		t.Errorf("ingest = %d", code)
	}
}

func TestLicenseNeedsLogin(t *testing.T) {
	srv, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password", Username: "admin", Password: "pw"}})
	for _, hdr := range []map[string]string{nil, {"Authorization": "Bearer secret"}} {
		if rec := do(t, srv.Handler(), "GET", "/api/v1/license", nil, hdr); rec.Code != 401 {
			t.Errorf("license with %v = %d, want 401", hdr, rec.Code)
		}
	}
}

func TestLicenseKeyFromEnv(t *testing.T) {
	testLogin(t)
	t.Setenv("LOGGINGCAMP_API_KEY", "k")
	t.Setenv("LOGGINGCAMP_LICENSE_KEY", "from-env")
	if cfg, err := LoadConfig(""); err != nil || cfg.LicenseKey != "from-env" {
		t.Errorf("LicenseKey = %q, %v", cfg.LicenseKey, err)
	}
}

func TestRefusalsAreCapped(t *testing.T) {
	var r refusals
	now := time.Now()
	for i := range maxRefused + 50 {
		r.add(fmt.Sprint("h", i), now)
	}
	if n := len(r.hosts(now)); n != maxRefused {
		t.Errorf("remembered %d hosts, want %d", n, maxRefused)
	}
}

const boughtKey = "LCAMP-1C285B2D-6CE6-4BC7-B8BE-ADB6A7E304DA"

// fakePolar answers license checks, and counts them. Its mode is granted,
// refused or down.
type fakePolar struct {
	mode atomic.Value
	asks atomic.Int32
	url  string
}

func newFakePolar(t *testing.T, mode string) *fakePolar {
	t.Helper()
	f := &fakePolar{}
	f.mode.Store(mode)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.asks.Add(1)
		switch f.mode.Load() {
		case "granted":
			fmt.Fprint(w, `{"id":"k","created_at":"2026-12-30T10:00:00Z","organization_id":"org","status":"granted","customer":{"billing_name":"Acme"}}`)
		case "refused":
			w.WriteHeader(404)
			fmt.Fprint(w, `{"error":"ResourceNotFound","detail":"Not found"}`)
		default:
			w.WriteHeader(502)
		}
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

// restart starts the server again as another version, on the same data, and
// runs the license check if there is one.
func (f *fakePolar) restart(srv *Server, version, released string) {
	srv.version, srv.cfg.Released = version, released
	srv.polar = license.Polar{API: f.url, Organization: "org", Client: http.DefaultClient}
	if srv.loadLicense() {
		srv.askPolar(context.Background())
	}
}

func TestBoughtLicense(t *testing.T) {
	polar := newFakePolar(t, "down")
	srv, st := newTestServer(t, Config{LicenseKey: boughtKey})
	want := func(what string, active bool, problem string, asks int32) {
		t.Helper()
		a := licenseOf(t, srv)
		if a.Active != active || (problem == "") != (a.Problem == "") || !strings.Contains(a.Problem, problem) {
			t.Errorf("%s: %+v", what, a)
		}
		if n := polar.asks.Swap(0); n != asks {
			t.Errorf("%s: asked Polar %d times, want %d", what, n, asks)
		}
	}

	polar.restart(srv, "v1.0.0", "2027-01-10")
	want("Polar is down", false, "couldn't be checked", 1)
	if code := agentSends(t, srv, "web-1"); code != 200 {
		t.Errorf("a host while waiting for Polar = %d", code)
	}
	polar.mode.Store("granted")
	srv.askPolar(context.Background())
	want("Polar is back", true, "", 1)
	for i := range 8 {
		if code := agentSends(t, srv, fmt.Sprintf("web-%d", i)); code != 200 {
			t.Errorf("licensed host %d = %d", i, code)
		}
	}
	if note, _ := st.Meta(licenseNote); note == "" || strings.Contains(note, boughtKey) {
		t.Errorf("note = %q", note)
	}

	polar.restart(srv, "v1.0.0", "2027-01-10")
	want("a restart", true, "", 0)
	polar.mode.Store("down")
	polar.restart(srv, "v1.1.0", "2027-06-01")
	want("an upgrade while Polar is down", true, "", 1)
	polar.mode.Store("granted")
	polar.restart(srv, "v1.1.0", "2027-06-01")
	want("the same upgrade, later", true, "", 1)
	polar.restart(srv, "v1.1.0", "2027-06-01")
	want("a restart after the upgrade", true, "", 0)
	polar.restart(srv, "v2.0.0", "2027-12-31")
	want("a version after the year", false, "2027-12-30", 1)
	polar.restart(srv, "v1.1.0", "2027-06-01")
	want("back to a covered version", true, "", 1)

	// After a refund, the next upgrade finds out. Known hosts stay.
	polar.mode.Store("refused")
	polar.restart(srv, "v1.1.0", "2027-06-01")
	want("a refund, before an upgrade", true, "", 0)
	polar.restart(srv, "v1.2.0", "2027-07-01")
	want("a refund, after an upgrade", false, "doesn't accept", 1)
	if code := agentSends(t, srv, "web-7"); code != 200 {
		t.Errorf("a known host after a refund = %d", code)
	}
	if code := agentSends(t, srv, "web-new"); code != 402 {
		t.Errorf("a new host after a refund = %d", code)
	}

	// Another key isn't covered by the first one's answer.
	polar.mode.Store("granted")
	polar.restart(srv, "v1.2.0", "2027-07-01")
	want("the refund was undone", true, "", 1)
	srv.cfg.LicenseKey = strings.Replace(boughtKey, "1C", "2D", 1)
	polar.mode.Store("refused")
	polar.restart(srv, "v1.2.0", "2027-07-01")
	want("a made-up key", false, "doesn't accept", 1)
}

func TestLicenseLoopKeepsTrying(t *testing.T) {
	defer func(d time.Duration) { licenseRetry = d }(licenseRetry)
	licenseRetry = 20 * time.Millisecond
	polar := newFakePolar(t, "down")
	srv, _ := newTestServer(t, Config{LicenseKey: boughtKey})
	srv.polar = license.Polar{API: polar.url, Organization: "org", Client: http.DefaultClient}
	done := make(chan struct{})
	go func() { srv.licenseLoop(context.Background()); close(done) }()
	for end := time.Now().Add(10 * time.Second); polar.asks.Load() < 3; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("stopped asking")
		}
	}
	polar.mode.Store("granted")
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("still asking after an answer")
	}
	if a := licenseOf(t, srv); !a.Active || a.Name != "Acme" {
		t.Errorf("license = %+v", a)
	}
}
