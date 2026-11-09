package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
)

func TestSilencesAndHistory(t *testing.T) {
	srv, st := newTestServer(t, Config{})
	cfg := AlertConfig{HostDownAfter: time.Hour, Rules: []Rule{{Name: "High CPU", Metric: "cpu.usage_pct", Op: ">", Threshold: 90}}}
	var sent []string
	newAlerter := func() *Alerter {
		a := NewAlerter(cfg, "", st, nil, quiet)
		a.notify = func(n Notice) { sent = append(sent, n.Status+" "+n.Host) }
		srv.alerter = a
		return a
	}
	a := newAlerter()
	h := srv.Handler()
	t0 := srv.now()
	cpu := func(at time.Time, host string, v float64) {
		t.Helper()
		if _, err := st.Ingest(model.Payload{Host: host, Points: []model.Point{{Metric: "cpu.usage_pct", Ts: at.Unix(), Value: v}}}, at); err != nil {
			t.Fatal(err)
		}
	}
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	alerts := func() (out struct {
		Active   []AlertStatus   `json:"active"`
		Silences []store.Silence `json:"silences"`
	}) {
		t.Helper()
		rec := do(t, h, "GET", "/api/v1/alerts", nil, nil)
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	history := func() []store.Incident {
		t.Helper()
		var out struct{ Incidents []store.Incident }
		json.Unmarshal(do(t, h, "GET", "/api/v1/alerts/history", nil, nil).Body.Bytes(), &out)
		return out.Incidents
	}
	mute := func(body string) store.Silence {
		t.Helper()
		rec := do(t, h, "POST", "/api/v1/silences", strings.NewReader(body), jsonHdr)
		var sl store.Silence
		if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &sl) != nil {
			t.Fatalf("mute %s = %d %s", body, rec.Code, rec.Body)
		}
		return sl
	}
	want := func(step string, msgs ...string) {
		t.Helper()
		if strings.Join(sent, ",") != strings.Join(msgs, ",") {
			t.Errorf("%s: sent %q, want %q", step, sent, msgs)
		}
		sent = nil
	}

	// A restart doesn't page again about an alert already sent, but does
	// send its resolution.
	cpu(at(0), "web-1", 95)
	a.Eval(at(0))
	want("fires", "firing web-1")
	a = newAlerter()
	cpu(at(30), "web-1", 96)
	a.Eval(at(30))
	if act := a.Active(); len(act) != 1 || act[0].State != "firing" || act[0].Since != at(0).Unix() {
		t.Errorf("after restart: %+v", act)
	}
	want("restart")
	cpu(at(60), "web-1", 20)
	a.Eval(at(60))
	want("resolves after restart", "resolved web-1")

	// Muted on one host: it fires quietly, and is announced if still
	// firing when the silence ends.
	sl := mute(`{"rule":"High CPU","host":"web-2","for":"1h"}`)
	cpu(at(100), "web-2", 99)
	a.Eval(at(100))
	want("muted")
	if act := alerts().Active; len(act) != 1 || act[0].MutedUntil != sl.Until {
		t.Errorf("active while muted: %+v", act)
	}
	if rec := do(t, h, "DELETE", "/api/v1/silences/"+strconv.FormatInt(sl.ID, 10), nil, nil); rec.Code != 204 {
		t.Fatalf("unmute = %d", rec.Code)
	}
	a.Eval(at(110))
	want("unmuted while firing", "firing web-2")
	cpu(at(120), "web-2", 10)
	a.Eval(at(120))
	want("resolves", "resolved web-2")

	// Muted everywhere: what fires and resolves inside it is never sent.
	mute(`{"rule":"High CPU","for":"30m"}`)
	cpu(at(200), "web-3", 99)
	a.Eval(at(200))
	cpu(at(210), "web-3", 10)
	a.Eval(at(210))
	want("muted rule")
	if s := alerts().Silences; len(s) != 1 || s[0].Host != "" {
		t.Errorf("silences = %+v", s)
	}

	hist := history()
	if len(hist) != 3 {
		t.Fatalf("history = %+v", hist)
	}
	for i, w := range []struct {
		host            string
		fired, resolved int
		muted           bool
	}{{"web-3", 200, 210, true}, {"web-2", 100, 120, false}, {"web-1", 0, 60, false}} {
		if in := hist[i]; in.Host != w.host || in.Fired != at(w.fired).Unix() || in.Resolved != at(w.resolved).Unix() || in.Muted != w.muted || in.Rule != "High CPU" {
			t.Errorf("history %d = %+v, want %+v", i, in, w)
		}
	}
	var detail AlertStatus
	if json.Unmarshal(hist[1].Detail, &detail); detail.Metric != "cpu.usage_pct" || detail.Value != 99 {
		t.Errorf("detail = %s", hist[1].Detail)
	}

	for _, bad := range []string{`{"rule":"High CPU","for":"999h"}`, `{"rule":"","for":"1h"}`, `{"rule":"x","for":"soon"}`} {
		if rec := do(t, h, "POST", "/api/v1/silences", strings.NewReader(bad), jsonHdr); rec.Code != 400 {
			t.Errorf("%s = %d", bad, rec.Code)
		}
	}
	if rec := do(t, h, "DELETE", "/api/v1/silences/999", nil, nil); rec.Code != 404 {
		t.Errorf("delete missing = %d", rec.Code)
	}
}

func TestWebhooks(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]string{}
	fails := 1 // the flaky hook fails once, then works
	hooks := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got[r.URL.Path] = append(got[r.URL.Path], string(b))
		switch {
		case r.URL.Path == "/gone":
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/flaky" && fails > 0:
			fails--
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer hooks.Close()
	old := retryWaits
	retryWaits = []time.Duration{0, time.Millisecond, time.Millisecond}
	defer func() { retryWaits = old }()

	_, st := newTestServer(t, Config{})
	cfg := AlertConfig{
		SlackWebhook: hooks.URL + "/slack", Webhooks: []string{hooks.URL + "/hook", hooks.URL + "/flaky", hooks.URL + "/gone"},
		HostDownAfter: time.Hour, EvalInterval: time.Hour,
		Rules: []Rule{{Name: "High CPU", Metric: "cpu.usage_pct", Op: ">", Threshold: 90}},
	}
	a := NewAlerter(cfg, "https://loggingcamp.example", st, nil, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go a.Run(ctx)

	t0 := time.Unix(1_700_000_000, 0)
	st.Ingest(model.Payload{Host: "web-1", Points: []model.Point{{Metric: "cpu.usage_pct", Ts: t0.Unix(), Value: 97}}}, t0)
	a.Eval(t0)
	st.Ingest(model.Payload{Host: "web-1", Points: []model.Point{{Metric: "cpu.usage_pct", Ts: t0.Unix() + 60, Value: 12}}}, t0.Add(time.Minute))
	a.Eval(t0.Add(time.Minute))

	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		done := len(got["/hook"]) == 2 && len(got["/slack"]) == 2 && len(got["/flaky"]) == 3 && len(got["/gone"]) == 2
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	var fired, resolved Notice
	if len(got["/hook"]) != 2 || json.Unmarshal([]byte(got["/hook"][0]), &fired) != nil || json.Unmarshal([]byte(got["/hook"][1]), &resolved) != nil {
		mu.Unlock()
		t.Fatalf("webhook got %q", got["/hook"])
	}
	if fired.Status != "firing" || fired.Rule != "High CPU" || fired.Host != "web-1" || fired.Value != 97 || fired.Metric != "cpu.usage_pct" ||
		fired.URL != "https://loggingcamp.example/#/host/web-1" || !strings.Contains(fired.Text, "High CPU") {
		t.Errorf("firing notice = %+v", fired)
	}
	if resolved.Status != "resolved" || resolved.Since != t0.Unix() || resolved.At != t0.Unix()+60 {
		t.Errorf("resolved notice = %+v", resolved)
	}
	var slack map[string]any
	if len(got["/slack"]) != 2 || json.Unmarshal([]byte(got["/slack"][0]), &slack) != nil || len(slack) != 1 || !strings.Contains(slack["text"].(string), "is firing") {
		t.Errorf("slack got %q", got["/slack"])
	}
	// Retried after a 503, in order; a 404 is not retried.
	if f := got["/flaky"]; len(f) != 3 || f[0] != f[1] || !strings.Contains(f[2], `"resolved"`) {
		t.Errorf("flaky got %d: %q", len(f), f)
	}
	if len(got["/gone"]) != 2 {
		t.Errorf("gone got %d posts, want one per notice", len(got["/gone"]))
	}
	mu.Unlock()

	res := a.Test(context.Background(), t0)
	if len(res) != 4 || res[0].To != "Slack" || res[0].Error != "" || res[3].Error != "404 Not Found" || strings.Contains(res[1].To, "/hook") {
		t.Errorf("test results = %+v", res)
	}
}

func TestWebhookConfig(t *testing.T) {
	testLogin(t)
	path := filepath.Join(t.TempDir(), "loggingcamp.yaml")
	os.WriteFile(path, []byte("api_keys: [k]\nalerts:\n  webhooks: ['${TEST_UNSET_HOOK}', 'https://ntfy.example/alerts']\n"), 0o600)
	cfg, err := LoadConfig(path)
	if err != nil || len(cfg.Alerts.Webhooks) != 1 || cfg.Alerts.Webhooks[0] != "https://ntfy.example/alerts" {
		t.Errorf("webhooks = %q, %v", cfg.Alerts.Webhooks, err)
	}
	os.WriteFile(path, []byte("api_keys: [k]\nalerts:\n  webhooks: ['ftp://x/secret-token']\n"), 0o600)
	if _, err := LoadConfig(path); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Errorf("bad webhook err = %v", err)
	}
}
