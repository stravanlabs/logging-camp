package server

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logstore"
	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
	"github.com/stravan-labs/logging-camp/internal/tracestore"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func newTestServer(t *testing.T, cfg Config) (*Server, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	logs, err := logstore.Open(filepath.Join(t.TempDir(), "logs"), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	traces, err := tracestore.Open(filepath.Join(t.TempDir(), "traces"), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { traces.Close() })
	if cfg.APIKeys == nil {
		cfg.APIKeys = []string{"secret"}
	}
	if cfg.UI == (UIConfig{}) {
		cfg.UI.Auth = "off" // most tests aren't about the login
	}
	if cfg.Alerts.HostDownAfter == 0 {
		cfg.Alerts.HostDownAfter = 2 * time.Minute
	}
	if cfg.Logs.Retention == 0 {
		cfg.Logs.Retention = 7 * 24 * time.Hour
	}
	return New(cfg, st, logs, traces, nil, "test", quiet), st
}

// testLogin gives LoadConfig a dashboard login, for tests about other settings.
func testLogin(t *testing.T) {
	t.Helper()
	t.Setenv("LOGGINGCAMP_UI_USERNAME", "admin")
	t.Setenv("LOGGINGCAMP_UI_PASSWORD", "pw")
}

func do(t *testing.T, h http.Handler, method, path string, body io.Reader, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestIngestAndQuery(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	h := srv.Handler()

	payload, _ := json.Marshal(model.Payload{Host: "web-1", Points: []model.Point{
		{Metric: "cpu.usage_pct", Value: 42}, {Metric: "disk.used_pct", Value: 70, Tags: map[string]string{"mount": "/"}},
	}})
	if rec := do(t, h, "POST", "/api/v1/ingest", bytes.NewReader(payload), nil); rec.Code != 401 {
		t.Errorf("ingest without key = %d, want 401", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/v1/ingest", bytes.NewReader(payload), map[string]string{"Authorization": "Bearer wrong"}); rec.Code != 401 {
		t.Errorf("ingest with wrong key = %d, want 401", rec.Code)
	}

	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write(payload)
	zw.Close()
	rec := do(t, h, "POST", "/api/v1/ingest", &gz, map[string]string{"Authorization": "Bearer secret", "Content-Encoding": "gzip"})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"accepted":2`) {
		t.Fatalf("gzip ingest = %d %s", rec.Code, rec.Body)
	}

	rec = do(t, h, "GET", "/api/v1/hosts", nil, nil)
	var hosts []hostSummary
	json.Unmarshal(rec.Body.Bytes(), &hosts)
	if len(hosts) != 1 || hosts[0].Status != "up" || hosts[0].Stats["cpu.usage_pct"] != 42 || hosts[0].Stats["disk.used_pct"] != 70 {
		t.Errorf("hosts = %s", rec.Body)
	}

	rec = do(t, h, "GET", "/api/v1/query?metric=disk.used_pct&tag=mount:/&range=1h", nil, nil)
	var qr struct {
		Step   int64          `json:"step"`
		Series []store.Result `json:"series"`
	}
	json.Unmarshal(rec.Body.Bytes(), &qr)
	if rec.Code != 200 || len(qr.Series) != 1 || qr.Series[0].Points[0][1] != 70 || qr.Step != 15 {
		t.Errorf("query = %d %s", rec.Code, rec.Body)
	}

	for _, bad := range []string{"/api/v1/query", "/api/v1/query?metric=x&range=nope", "/api/v1/query?metric=x&agg=median", "/api/v1/query?metric=x&tag=novalue"} {
		if rec := do(t, h, "GET", bad, nil, nil); rec.Code != 400 {
			t.Errorf("GET %s = %d, want 400", bad, rec.Code)
		}
	}

	if rec := do(t, h, "DELETE", "/api/v1/hosts/web-1", nil, nil); rec.Code != 204 {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/hosts/web-1", nil, nil); rec.Code != 404 {
		t.Errorf("deleted host = %d, want 404", rec.Code)
	}
}

func TestUIAuth(t *testing.T) {
	srv, _ := newTestServer(t, Config{UI: UIConfig{Username: "admin", Password: "pw"}})
	h := srv.Handler()
	if rec := do(t, h, "GET", "/api/v1/hosts", nil, nil); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("no auth = %d, want 401 with a challenge", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/v1/hosts", nil)
	req.SetBasicAuth("admin", "pw")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("basic auth = %d", rec.Code)
	}
	// The agent key only sends data in. It can't read or change anything.
	for _, hdr := range []map[string]string{{"X-Api-Key": "secret"}, {"Authorization": "Bearer secret"}} {
		if rec := do(t, h, "GET", "/api/v1/hosts", nil, hdr); rec.Code != 401 {
			t.Errorf("api key %v on read API = %d, want 401", hdr, rec.Code)
		}
		if rec := do(t, h, "POST", "/api/v1/silences", strings.NewReader(`{"rule":"High CPU","for":"4h"}`),
			map[string]string{"Content-Type": "application/json", "Authorization": hdr["Authorization"], "X-Api-Key": hdr["X-Api-Key"]}); rec.Code != 401 {
			t.Errorf("api key %v muting alerts = %d, want 401", hdr, rec.Code)
		}
	}
	if rec := do(t, h, "GET", "/healthz", nil, nil); rec.Code != 200 {
		t.Errorf("healthz should stay open, got %d", rec.Code)
	}
}

func TestLoginLimit(t *testing.T) {
	srv, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password", Username: "admin", Password: "pw"}})
	clock := time.Unix(1_792_000_000, 0)
	srv.now = func() time.Time { return clock }
	h := srv.Handler()
	login := func(addr, pass string) int {
		req := httptest.NewRequest("GET", "/api/v1/hosts", nil)
		req.RemoteAddr = addr
		if pass != "" {
			req.SetBasicAuth("admin", pass)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	// A browser's first request carries no login. That isn't a wrong guess.
	for range 20 {
		if code := login("192.0.2.1:1000", ""); code != 401 {
			t.Fatalf("no login = %d, want 401", code)
		}
	}
	for i := range loginBurst {
		if code := login("192.0.2.1:1000", "guess"); code != 401 {
			t.Fatalf("wrong login %d = %d, want 401", i+1, code)
		}
	}
	// Out of tries: refused without checking, even the right password, so
	// a guess can't be confirmed while waiting.
	if code := login("192.0.2.1:1001", "pw"); code != 429 {
		t.Errorf("right password while waiting = %d, want 429", code)
	}
	if code := login("198.51.100.7:1000", "pw"); code != 200 {
		t.Errorf("another address = %d, want 200", code)
	}
	// IPv6 addresses in one /64 share their tries.
	for range loginBurst {
		login("[2001:db8::1]:1000", "guess")
	}
	if code := login("[2001:db8::2]:1000", "pw"); code != 429 {
		t.Errorf("same /64 = %d, want 429", code)
	}
	if code := login("[2001:db8:0:1::1]:1000", "pw"); code != 200 {
		t.Errorf("another /64 = %d, want 200", code)
	}
	clock = clock.Add(loginRefill)
	if code := login("192.0.2.1:1000", "pw"); code != 200 {
		t.Errorf("after the wait = %d, want 200", code)
	}
	if code := login("192.0.2.1:1000", "guess"); code != 401 {
		t.Errorf("one more guess = %d, want 401", code)
	}
	if code := login("192.0.2.1:1000", "guess"); code != 429 {
		t.Errorf("guess before the next try is earned = %d, want 429", code)
	}
}

func TestLoginLimiterForgetsIdle(t *testing.T) {
	l := newLoginLimiter()
	t0 := time.Unix(1_792_000_000, 0)
	for i := range maxLoginAddrs {
		l.fail(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), t0)
	}
	extra := netip.MustParseAddr("192.0.2.9")
	l.fail(extra, t0)
	if len(l.addrs) != maxLoginAddrs || l.addrs[extra] != nil {
		t.Errorf("full limiter tracked a new address: %d addresses", len(l.addrs))
	}
	// Once the others have earned back their tries, they're forgotten.
	l.fail(extra, t0.Add(loginRefill))
	if len(l.addrs) != 1 || l.addrs[extra] == nil {
		t.Errorf("idle addresses kept: %d addresses", len(l.addrs))
	}
}

func TestSecurityHeaders(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	for _, path := range []string{"/healthz", "/api/v1/hosts"} {
		rec := do(t, srv.Handler(), "GET", path, nil, nil)
		for k, want := range map[string]string{"X-Frame-Options": "DENY", "Content-Security-Policy": "frame-ancestors 'none'", "X-Content-Type-Options": "nosniff"} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s: %s = %q, want %q", path, k, got, want)
			}
		}
	}
}

func TestPlainPublicURL(t *testing.T) {
	for raw, want := range map[string]bool{
		"":                          false,
		"https://logs.example.com":  false,
		"http://logs.example.com":   true,
		"http://10.0.0.5:7070":      true,
		"http://localhost:7070":     false,
		"http://127.0.0.1:7070":     false,
		"http://[::1]:7070":         false,
		"http://camp.localhost:707": false,
	} {
		if got := plainPublicURL(raw); got != want {
			t.Errorf("plainPublicURL(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestUIAuthFailsClosed(t *testing.T) {
	// A config that never went through LoadConfig has no auth mode and no
	// login. It must not fall open, and an empty login must not match.
	srv, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password"}})
	h := srv.Handler()
	if rec := do(t, h, "GET", "/api/v1/hosts", nil, nil); rec.Code != 401 {
		t.Errorf("no login configured = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest("GET", "/api/v1/hosts", nil)
	req.SetBasicAuth("", "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("empty basic auth = %d, want 401", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/hosts", nil, map[string]string{"X-Api-Key": "secret"}); rec.Code != 401 {
		t.Errorf("api key = %d, want 401", rec.Code)
	}

	open, _ := newTestServer(t, Config{UI: UIConfig{Auth: "off"}})
	if rec := do(t, open.Handler(), "GET", "/api/v1/hosts", nil, nil); rec.Code != 200 {
		t.Errorf("ui.auth off = %d, want 200", rec.Code)
	}
}

func TestLoadConfigNeedsLogin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "loggingcamp.yaml")
	t.Setenv("LOGGINGCAMP_API_KEY", "")
	t.Setenv("LOGGINGCAMP_UI_USERNAME", "")
	t.Setenv("LOGGINGCAMP_UI_PASSWORD", "")

	os.WriteFile(path, []byte("api_keys: [k]\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "needs a login") {
		t.Errorf("no login: want an error, got %v", err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nui: {username: admin}\n"), 0o600)
	if _, err := LoadConfig(path); err == nil {
		t.Error("username without password: want an error")
	}
	os.WriteFile(path, []byte("api_keys: [k]\nui: {auth: maybe}\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "not password or off") {
		t.Errorf("bad auth mode: want an error, got %v", err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nui: {auth: off}\n"), 0o600)
	if cfg, err := LoadConfig(path); err != nil || cfg.UI.Auth != "off" {
		t.Errorf("ui.auth off: cfg.UI=%+v err=%v", cfg.UI, err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nui: {auth: off}\ntls_cert: cert.pem\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "tls_cert and tls_key") {
		t.Errorf("tls_cert without tls_key: want an error, got %v", err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nui: {auth: off}\ntls_cert: cert.pem\ntls_key: key.pem\n"), 0o600)
	if cfg, err := LoadConfig(path); err != nil || cfg.TLSKey != "key.pem" {
		t.Errorf("tls_cert and tls_key: cfg.TLSKey=%q err=%v", cfg.TLSKey, err)
	}

	os.WriteFile(path, []byte("api_keys: [k]\n"), 0o600)
	t.Setenv("LOGGINGCAMP_UI_USERNAME", "admin")
	t.Setenv("LOGGINGCAMP_UI_PASSWORD", "pw")
	cfg, err := LoadConfig(path)
	if err != nil || cfg.UI.Auth != "password" || cfg.UI.Username != "admin" || cfg.UI.Password != "pw" {
		t.Errorf("login from env: cfg.UI=%+v err=%v", cfg.UI, err)
	}
}

func TestAlerter(t *testing.T) {
	_, st := newTestServer(t, Config{})
	cfg := AlertConfig{
		HostDownAfter: 2 * time.Minute,
		Rules:         []Rule{{Name: "High CPU", Metric: "cpu.usage_pct", Op: ">", Threshold: 90, For: time.Minute}},
	}
	a := NewAlerter(cfg, "https://loggingcamp.example", st, nil, quiet)
	var sent []string
	a.notify = func(n Notice) { sent = append(sent, n.Text) }

	t0 := time.Unix(1_700_000_000, 0)
	ingest := func(at time.Time, v float64) {
		t.Helper()
		if _, err := st.Ingest(model.Payload{Host: "web-1", Points: []model.Point{{Metric: "cpu.usage_pct", Ts: at.Unix(), Value: v}}}, at); err != nil {
			t.Fatal(err)
		}
	}

	ingest(t0, 95)
	a.Eval(t0)
	if act := a.Active(); len(act) != 1 || act[0].State != "pending" || len(sent) != 0 {
		t.Fatalf("after first breach: active=%+v sent=%v", act, sent)
	}

	ingest(t0.Add(61*time.Second), 97)
	a.Eval(t0.Add(61 * time.Second))
	if act := a.Active(); len(act) != 1 || act[0].State != "firing" || len(sent) != 1 {
		t.Fatalf("after hold: active=%+v sent=%v", act, sent)
	}
	if !strings.Contains(sent[0], "High CPU") || !strings.Contains(sent[0], "97") || !strings.Contains(sent[0], "loggingcamp.example/#/host/web-1") {
		t.Errorf("firing message = %q", sent[0])
	}

	// Still breaching: no repeat notification.
	a.Eval(t0.Add(70 * time.Second))
	if len(sent) != 1 {
		t.Errorf("re-notified while still firing: %v", sent)
	}

	ingest(t0.Add(80*time.Second), 20)
	a.Eval(t0.Add(80 * time.Second))
	if len(a.Active()) != 0 || len(sent) != 2 || !strings.Contains(sent[1], "resolved") {
		t.Errorf("after recovery: active=%+v sent=%v", a.Active(), sent)
	}

	// The host goes quiet: host-down fires, and the CPU rule stays frozen
	// instead of resolving.
	ingest(t0.Add(90*time.Second), 99)
	a.Eval(t0.Add(90 * time.Second)) // pending again
	a.Eval(t0.Add(10 * time.Minute))
	var down bool
	for _, s := range a.Active() {
		if s.Rule == hostDownRule && s.State == "firing" {
			down = true
		}
	}
	if !down || !strings.Contains(sent[len(sent)-1], "Host down") {
		t.Errorf("want host down firing, active=%+v sent=%v", a.Active(), sent)
	}
	if len(a.Active()) != 2 {
		t.Errorf("want the frozen CPU alert to stay listed, got %+v", a.Active())
	}
}

func TestLoadConfig(t *testing.T) {
	testLogin(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "loggingcamp.yaml")
	os.WriteFile(path, []byte(`
listen: ":9999"
api_keys: ["${TEST_LOGGINGCAMP_KEY}"]
alerts:
  rules:
    - name: Disk full
      metric: disk.used_pct
      op: ">"
      threshold: 90
      for: 5m
`), 0o600)
	t.Setenv("TEST_LOGGINGCAMP_KEY", "from-env")
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":9999" || cfg.APIKeys[0] != "from-env" || cfg.Alerts.Rules[0].For != 5*time.Minute || cfg.Retention != 7*24*time.Hour {
		t.Errorf("cfg = %+v", cfg)
	}

	os.WriteFile(path, []byte("api_keys: [k]\nalerts:\n  rules:\n    - {name: x, metric: y, op: '=>', threshold: 1}\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "op must be") {
		t.Errorf("want bad op error, got %v", err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nlisten_on: ':1'\n"), 0o600)
	if _, err := LoadConfig(path); err == nil {
		t.Error("want an error for an unknown key")
	}
	os.WriteFile(path, nil, 0o600)
	t.Setenv("LOGGINGCAMP_API_KEY", "")
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "no API keys") {
		t.Errorf("want missing key error, got %v", err)
	}
}

func TestLogEndpoints(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	now := time.Unix(1_792_000_000, 0)
	srv.now = func() time.Time { return now }
	h := srv.Handler()
	auth := map[string]string{"Authorization": "Bearer secret"}

	payload, _ := json.Marshal(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Lines: []model.LogLine{
		{Ts: now.Add(-2 * time.Minute).UnixMilli(), Source: "laravel", Message: "[2026-10-21 12:00:00] production.ERROR: Payment declined", Attrs: map[string]string{"order": "A-1001"}},
		{Ts: now.Add(-time.Minute).UnixMilli(), Source: "laravel", Message: "Order placed"},
	}})
	if rec := do(t, h, "POST", "/api/v1/logs", bytes.NewReader(payload), nil); rec.Code != 401 {
		t.Errorf("log ingest without key = %d", rec.Code)
	}
	if rec := do(t, h, "POST", "/api/v1/logs", bytes.NewReader(payload), auth); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"accepted":2`) {
		t.Fatalf("log ingest = %d %s", rec.Code, rec.Body)
	}

	otlpJSON := `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"worker"}},{"key":"host.name","value":{"stringValue":"web-1"}}]},
		"scopeLogs":[{"logRecords":[{"severityNumber":17,"body":{"stringValue":"job crashed"}}]}]}]}`
	rec := do(t, h, "POST", "/v1/logs", strings.NewReader(otlpJSON), map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"})
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != "{}" {
		t.Fatalf("otlp json = %d %s", rec.Code, rec.Body)
	}
	// An empty protobuf request is valid and gets an empty protobuf reply.
	rec = do(t, h, "POST", "/v1/logs", bytes.NewReader(nil), map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/x-protobuf"})
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/x-protobuf" || rec.Body.Len() != 0 {
		t.Errorf("otlp protobuf = %d %q", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/v1/logs", strings.NewReader("\x0a\xff"), auth); rec.Code != 400 {
		t.Errorf("bad protobuf = %d", rec.Code)
	}

	type logsResp struct {
		Lines []logstore.Line `json:"lines"`
		Next  *string         `json:"next"`
		Head  int64           `json:"head"`
	}
	get := func(path string) logsResp {
		t.Helper()
		rec := do(t, h, "GET", path, nil, nil)
		if rec.Code != 200 {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
		}
		var r logsResp
		json.Unmarshal(rec.Body.Bytes(), &r)
		return r
	}
	all := get("/api/v1/logs?range=1h")
	if len(all.Lines) != 3 || all.Lines[0].Message != "job crashed" || all.Lines[0].Source != "worker" || all.Next != nil {
		t.Fatalf("all = %+v", all)
	}
	if r := get("/api/v1/logs?range=1h&level=error&q=declined"); len(r.Lines) != 1 || r.Lines[0].Attrs["order"] != "A-1001" {
		t.Errorf("search = %+v", r)
	}
	if r := get("/api/v1/logs?range=1h&q=A-1001"); len(r.Lines) != 1 {
		t.Errorf("attr search = %+v", r)
	}
	if r := get("/api/v1/logs?range=1h&q=" + url.QueryEscape("order:A-1001 env:prod")); len(r.Lines) != 1 {
		t.Errorf("field search = %+v", r)
	}
	if rec := do(t, h, "GET", "/api/v1/logs?range=1h&q="+url.QueryEscape("order:>abc"), nil, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "needs a number") {
		t.Errorf("bad field search = %d %s", rec.Code, rec.Body)
	}
	if r := get("/api/v1/logs?range=1h&tag=env:prod&limit=1"); len(r.Lines) != 1 || r.Lines[0].Message != "Order placed" || r.Next == nil {
		t.Errorf("tag filter page = %+v", r)
	} else if r2 := get("/api/v1/logs?range=1h&tag=env:prod&limit=1&before=" + *r.Next); len(r2.Lines) != 1 || !strings.Contains(r2.Lines[0].Message, "declined") {
		t.Errorf("second page = %+v", r2)
	}
	if r := get("/api/v1/logs?range=1h&after=" + strconv.FormatInt(all.Head, 10)); len(r.Lines) != 0 || r.Head != all.Head {
		t.Errorf("tail with nothing new = %+v", r)
	}

	rec = do(t, h, "GET", "/api/v1/logs/histogram?range=10m&step=60", nil, nil)
	var hist struct {
		Step    int64     `json:"step"`
		Levels  []string  `json:"levels"`
		Buckets [][]int64 `json:"buckets"`
	}
	json.Unmarshal(rec.Body.Bytes(), &hist)
	var errs int64
	for _, b := range hist.Buckets {
		errs += b[1+slices.Index(hist.Levels, "error")]
	}
	if rec.Code != 200 || hist.Step != 60 || len(hist.Buckets) < 10 || errs != 2 {
		t.Errorf("histogram = %d %s", rec.Code, rec.Body)
	}

	// Charting a field: count by source, then a missing fn's field.
	rec = do(t, h, "GET", "/api/v1/logs/stats?range=10m&step=600&fn=count&by=source", nil, nil)
	var stats struct {
		Step   int64 `json:"step"`
		Series []struct {
			Group  string     `json:"group"`
			Points []*float64 `json:"points"`
		} `json:"series"`
	}
	json.Unmarshal(rec.Body.Bytes(), &stats)
	if rec.Code != 200 || stats.Step != 600 || len(stats.Series) != 2 || stats.Series[0].Group != "laravel" {
		t.Errorf("stats = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/v1/logs/stats?range=10m&fn=p95", nil, nil); rec.Code != 400 || !strings.Contains(rec.Body.String(), "needs a field") {
		t.Errorf("stats without field = %d %s", rec.Code, rec.Body)
	}

	rec = do(t, h, "GET", "/api/v1/logs/context?id="+strconv.FormatInt(all.Lines[1].ID, 10), nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "declined") || strings.Contains(rec.Body.String(), "job crashed") {
		t.Errorf("context = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/v1/logs/facets", nil, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"sources":["laravel","worker"]`) {
		t.Errorf("facets = %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{"/api/v1/logs?level=loud", "/api/v1/logs?range=soon", "/api/v1/logs?before=x", "/api/v1/logs/context", "/api/v1/logs?from=10&to=5"} {
		if rec := do(t, h, "GET", bad, nil, nil); rec.Code != 400 {
			t.Errorf("GET %s = %d, want 400", bad, rec.Code)
		}
	}

	// Removing a host removes its logs too.
	do(t, h, "POST", "/api/v1/ingest", strings.NewReader(`{"host":"web-1","points":[{"metric":"cpu.usage_pct","value":1}]}`), auth)
	if rec := do(t, h, "DELETE", "/api/v1/hosts/web-1", nil, nil); rec.Code != 204 {
		t.Fatalf("delete = %d", rec.Code)
	}
	if r := get("/api/v1/logs?range=1h"); len(r.Lines) != 0 {
		t.Errorf("logs after host delete = %+v", r.Lines)
	}
}

func TestLogsConfig(t *testing.T) {
	testLogin(t)
	for in, want := range map[string]int64{"20GB": 20e9, "1.5GiB": 1610612736, "500mb": 500e6, "2048": 2048, "10 KB": 10e3} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "big", "-1GB", "3 parsecs"} {
		if _, err := parseSize(bad); err == nil {
			t.Errorf("parseSize(%q) accepted", bad)
		}
	}
	cfg := Config{DB: "/data/loggingcamp.db"}
	if cfg.LogsDir() != "/data/loggingcamp-logs" {
		t.Errorf("LogsDir = %q", cfg.LogsDir())
	}
	path := filepath.Join(t.TempDir(), "u.yaml")
	os.WriteFile(path, []byte("api_keys: [k]\nretention: 72h\nlogs: {max_size: 5GB}\n"), 0o600)
	got, err := LoadConfig(path)
	if err != nil || got.Logs.Retention != 72*time.Hour || got.Logs.MaxBytes != 5e9 || got.Logs.Redactor() == nil {
		t.Errorf("logs config = %+v, %v", got.Logs, err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nlogs: {redact: off}\n"), 0o600)
	if got, err := LoadConfig(path); err != nil || got.Logs.Redactor() != nil {
		t.Errorf("redact off = %+v, %v", got.Logs, err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nlogs: {redact: maybe}\n"), 0o600)
	if _, err := LoadConfig(path); err == nil {
		t.Error("logs.redact: maybe accepted")
	}
}

// loginAs sends one dashboard request and returns the response.
func loginAs(h http.Handler, remote, xff, pass string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/v1/hosts", nil)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	req.SetBasicAuth("admin", pass)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSignedInBrowserSkipsTheWait(t *testing.T) {
	srv, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password", Username: "admin", Password: "pw"}})
	h := srv.Handler()
	const proxy = "10.0.0.2:5000" // not trusted: everyone shares its address

	rec := loginAs(h, proxy, "", "pw", nil)
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == signedInCookie {
			cookie = c
		}
	}
	if rec.Code != 200 || cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("sign in = %d, cookie %+v", rec.Code, cookie)
	}
	if again := loginAs(h, proxy, "", "pw", cookie); len(again.Result().Cookies()) != 0 {
		t.Error("cookie sent again to a browser that already has it")
	}

	// Someone guesses through the same address until it has to wait.
	for range loginBurst {
		loginAs(h, proxy, "", "guess", nil)
	}
	if code := loginAs(h, proxy, "", "pw", nil).Code; code != 429 {
		t.Errorf("right password, no cookie = %d, want 429", code)
	}
	if code := loginAs(h, proxy, "", "pw", cookie).Code; code != 200 {
		t.Errorf("signed-in browser = %d, want 200", code)
	}
	// The cookie skips the wait, not the password.
	if code := loginAs(h, proxy, "", "guess", cookie).Code; code != 401 {
		t.Errorf("cookie with a wrong password = %d, want 401", code)
	}
	forged := &http.Cookie{Name: signedInCookie, Value: "made-up"}
	if code := loginAs(h, proxy, "", "pw", forged).Code; code != 429 {
		t.Errorf("made-up cookie = %d, want 429", code)
	}
	// A restart, or a new password, retires old cookies.
	other, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password", Username: "admin", Password: "pw"}})
	if other.signedInToken == srv.signedInToken {
		t.Error("two servers made the same cookie")
	}
}

func TestTrustedProxies(t *testing.T) {
	srv, _ := newTestServer(t, Config{UI: UIConfig{Auth: "password", Username: "admin", Password: "pw"}, TrustedProxies: []string{"10.0.0.0/8"}})
	var logs bytes.Buffer
	srv.log = slog.New(slog.NewTextHandler(&logs, nil))
	h := srv.Handler()
	const proxy = "10.0.0.2:5000"

	for range loginBurst {
		loginAs(h, proxy, "203.0.113.5", "guess", nil)
	}
	for _, c := range []struct {
		name, xff string
		want      int
	}{
		{"the guesser", "203.0.113.5", 429},
		{"another visitor through the same proxy", "203.0.113.6", 200},
		{"the guesser naming someone else first", "203.0.113.6, 203.0.113.5", 429},
		{"a visitor behind two of our proxies", "203.0.113.6, 10.0.0.3", 200},
	} {
		if code := loginAs(h, proxy, c.xff, "pw", nil).Code; code != c.want {
			t.Errorf("%s (X-Forwarded-For %q) = %d, want %d", c.name, c.xff, code, c.want)
		}
	}

	// From an address that isn't a trusted proxy, X-Forwarded-For is ignored,
	// so changing it doesn't escape the wait.
	for i := range loginBurst {
		loginAs(h, "198.51.100.9:5000", "203.0.113."+strconv.Itoa(100+i), "guess", nil)
	}
	if code := loginAs(h, "198.51.100.9:5000", "203.0.113.200", "pw", nil).Code; code != 429 {
		t.Errorf("untrusted sender changing X-Forwarded-For = %d, want 429", code)
	}
	if n := strings.Count(logs.String(), "isn't in trusted_proxies"); n != 1 {
		t.Errorf("untrusted proxy warning logged %d times, want once", n)
	}
}

func TestTrustedProxiesConfig(t *testing.T) {
	testLogin(t)
	path := filepath.Join(t.TempDir(), "loggingcamp.yaml")
	os.WriteFile(path, []byte("api_keys: [k]\ntrusted_proxies: [10.0.0.2, 10.0.0.0/8, 'fd00::/8', '::ffff:192.0.2.1']\n"), 0o600)
	if _, err := LoadConfig(path); err != nil {
		t.Errorf("good proxies: %v", err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\ntrusted_proxies: [my-proxy]\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || !strings.Contains(err.Error(), "trusted_proxies") {
		t.Errorf("bad proxy: want an error, got %v", err)
	}
}
