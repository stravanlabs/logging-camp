package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

var jsonHdr = map[string]string{"Content-Type": "application/json"}

func TestSavedSearches(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	h := srv.Handler()

	body := `{"name":"API errors","q":"status:>=500","host":"api-*","level":"error,warn","alert":{"op":">","threshold":5,"window":"300s"}}`
	if rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(body), nil); rec.Code != 415 {
		t.Errorf("save without JSON content type = %d, want 415", rec.Code)
	}
	rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(body), jsonHdr)
	if rec.Code != 201 {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	var saved struct {
		ID    int64
		Alert struct{ Window string }
	}
	json.Unmarshal(rec.Body.Bytes(), &saved)
	if saved.ID == 0 || saved.Alert.Window != "5m" {
		t.Errorf("saved = %s", rec.Body)
	}
	if rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(body), jsonHdr); rec.Code != 409 {
		t.Errorf("duplicate name = %d, want 409", rec.Code)
	}
	for _, bad := range []string{
		`{"name":""}`,
		`{"name":"x","q":"level:loud"}`,
		`{"name":"x","level":"loud"}`,
		`{"name":"x","alert":{"op":"=","threshold":1,"window":"5m"}}`,
		`{"name":"x","alert":{"op":">","threshold":1,"window":"5s"}}`,
		`{"name":"x","alert":{"op":"<","threshold":0,"window":"5m"}}`,
		// Huge globs once compiled into regexps too large for Go, and the
		// alert loop crashed the server on every restart.
		`{"name":"x","host":"` + strings.Repeat("*", 2_000_000) + `","alert":{"op":">","threshold":1,"window":"5m"}}`,
		`{"name":"x","source":"` + strings.Repeat("a", 201) + `"}`,
		`{"name":"x","q":"host:` + strings.Repeat("?", 201) + `"}`,
	} {
		if rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(bad), jsonHdr); rec.Code != 400 {
			t.Errorf("%.80s = %d, want 400", bad, rec.Code)
		}
	}

	path := fmt.Sprintf("/api/v1/searches/%d", saved.ID)
	if rec := do(t, h, "PUT", path, strings.NewReader(`{"name":"API 5xx","q":"status:>=500"}`), jsonHdr); rec.Code != 200 {
		t.Errorf("rename = %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/v1/searches", nil, nil)
	if !strings.Contains(rec.Body.String(), `"name":"API 5xx"`) || strings.Contains(rec.Body.String(), `"alert"`) {
		t.Errorf("list after rename = %s", rec.Body)
	}
	if rec := do(t, h, "DELETE", path, nil, nil); rec.Code != 204 {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", path, nil, nil); rec.Code != 404 {
		t.Errorf("delete again = %d, want 404", rec.Code)
	}
}

func TestLogAlerts(t *testing.T) {
	srv, st := newTestServer(t, Config{})
	cfg := AlertConfig{
		HostDownAfter: 2 * time.Minute,
		Rules:         []Rule{{Name: "Panics", Logs: "panic", Window: 10 * time.Minute, Op: ">", Threshold: 0}},
	}
	a := NewAlerter(cfg, "https://loggingcamp.example", st, srv.logs, quiet)
	var sent []string
	a.notify = func(n Notice) { sent = append(sent, n.Text) }
	h := srv.Handler()
	body := `{"name":"Checkout 5xx","q":"status:>=500","host":"api-*","alert":{"op":">","threshold":2,"window":"5m"}}`
	if rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(body), jsonHdr); rec.Code != 201 {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/api/v1/searches", strings.NewReader(`{"name":"Heartbeat","q":"heartbeat","alert":{"op":"<","threshold":1,"window":"5m"}}`), jsonHdr); rec.Code != 201 {
		t.Fatalf("save = %d %s", rec.Code, rec.Body)
	}

	t0 := srv.now()
	log := func(at time.Time, host, msg string) {
		t.Helper()
		if _, err := srv.logs.Ingest(model.LogPayload{Host: host, Lines: []model.LogLine{{Ts: at.UnixMilli(), Message: msg}}}, at); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		log(t0.Add(time.Duration(i)*time.Second), "api-1", `{"msg":"checkout failed","status":502}`)
	}
	log(t0, "web-1", `{"msg":"checkout failed","status":502}`) // not an api host
	log(t0, "api-1", "heartbeat ok")
	a.Eval(t0.Add(5 * time.Second))
	firing := map[string]AlertStatus{}
	for _, s := range a.Active() {
		firing[s.Rule] = s
	}
	if s := firing["Checkout 5xx"]; s.Value != 3 || s.State != "firing" || s.Kind != "logs" || s.Link != "#/logs?host=api-%2A&q=status%3A%3E%3D500" {
		t.Errorf("checkout alert = %+v", s)
	}
	if _, ok := firing["Heartbeat"]; ok {
		t.Error("heartbeat should be quiet while lines arrive")
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "3 log lines matched `status:>=500` on api-* in the last 5m (> 2)") ||
		!strings.Contains(sent[0], "https://loggingcamp.example/#/logs?host=api-%2A&q=status%3A%3E%3D500|open") {
		t.Errorf("sent = %q", sent)
	}

	// Ten minutes on, the errors are out of the window and the heartbeat
	// has stopped.
	log(t0.Add(9*time.Minute), "api-1", "panic: nil map")
	a.Eval(t0.Add(10 * time.Minute))
	firing = map[string]AlertStatus{}
	for _, s := range a.Active() {
		firing[s.Rule] = s
	}
	if _, ok := firing["Checkout 5xx"]; ok {
		t.Error("checkout alert should have resolved")
	}
	if firing["Heartbeat"].State != "firing" || firing["Panics"].State != "firing" {
		t.Errorf("want heartbeat and panics firing: %+v", firing)
	}
	if !strings.Contains(strings.Join(sent, "\n"), "*Checkout 5xx* resolved") {
		t.Errorf("no resolve message: %q", sent)
	}
}

func TestLogRuleConfig(t *testing.T) {
	testLogin(t)
	for _, tc := range []struct {
		yaml, err string
	}{
		{"alerts:\n  rules:\n    - {name: Panics, logs: panic, op: '>', threshold: 0}\n", ""},
		{"alerts:\n  rules:\n    - {name: Both, metric: cpu.usage_pct, logs: panic, op: '>', threshold: 0}\n", "either a metric or a logs search"},
		{"alerts:\n  rules:\n    - {name: Neither, op: '>', threshold: 0}\n", "either a metric or a logs search"},
	} {
		cfg, err := loadYAML(t, "api_keys: [k]\n"+tc.yaml)
		if tc.err == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.yaml, err)
			} else if cfg.Alerts.Rules[0].Window != 5*time.Minute {
				t.Errorf("default window = %v", cfg.Alerts.Rules[0].Window)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: err = %v, want %q", tc.yaml, err, tc.err)
		}
	}
}

func TestPatternsAndValuesAPI(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	h := srv.Handler()
	now := srv.now()
	var lines []model.LogLine
	for i := range 4 {
		lines = append(lines, model.LogLine{Ts: now.UnixMilli() - int64(i)*1000, Message: fmt.Sprintf(`{"msg":"order %d shipped","carrier":"ups"}`, i)})
	}
	if _, err := srv.logs.Ingest(model.LogPayload{Host: "web-1", Lines: lines}, now); err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, "GET", "/api/v1/logs/patterns?range=1h", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"template":"order \u003cnum\u003e shipped"`) || !strings.Contains(rec.Body.String(), `"count":4`) {
		t.Errorf("patterns = %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/v1/logs/values?range=1h&key=carrier", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `{"value":"ups","count":4}`) {
		t.Errorf("values = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/v1/logs/values?range=1h", nil, nil); rec.Code != 400 {
		t.Errorf("values without key = %d", rec.Code)
	}
}

func loadYAML(t *testing.T, text string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "loggingcamp.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return LoadConfig(path)
}
