package server

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
	"github.com/stravan-labs/logging-camp/internal/tracestore"
)

func TestOTLPMetrics(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	now := time.Unix(1_792_000_000, 0)
	srv.now = func() time.Time { return now }
	h := srv.Handler()
	hdr := map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"}
	start := now.Add(-time.Hour)

	export := func(at time.Time, total int) string {
		return fmt.Sprintf(`{"resourceMetrics":[{"resource":{"attributes":[{"key":"host.name","value":{"stringValue":"web-1"}},{"key":"service.name","value":{"stringValue":"checkout"}}]},
		  "scopeMetrics":[{"metrics":[{"name":"http.server.requests","sum":{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[
		    {"startTimeUnixNano":"%d","timeUnixNano":"%d","asInt":"%d"}]}}]}]}]}`,
			start.UnixNano(), at.UnixNano(), total)
	}
	if rec := do(t, h, "POST", "/v1/metrics", strings.NewReader(export(now, 100)), nil); rec.Code != 401 {
		t.Errorf("metrics without key = %d, want 401", rec.Code)
	}
	for i, total := range []int{100, 220} {
		now = time.Unix(1_792_000_000+int64(i)*60, 0)
		if rec := do(t, h, "POST", "/otlp/v1/metrics", strings.NewReader(export(now, total)), hdr); rec.Code != 200 || rec.Body.String() != "{}\n" {
			t.Fatalf("export %d = %d %q", i, rec.Code, rec.Body)
		}
	}
	rec := do(t, h, "GET", "/api/v1/query?metric=http.server.requests_per_s&tag=service:checkout&range=1h", nil, nil)
	var qr struct {
		Series []store.Result `json:"series"`
	}
	json.Unmarshal(rec.Body.Bytes(), &qr)
	if rec.Code != 200 || len(qr.Series) != 1 || len(qr.Series[0].Points) != 1 || qr.Series[0].Points[0][1] != 2 {
		t.Errorf("rate query = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "POST", "/v1/metrics", strings.NewReader("\x0a\xff"), map[string]string{"Authorization": "Bearer secret"}); rec.Code != 400 {
		t.Errorf("bad protobuf = %d, want 400", rec.Code)
	}
}

func TestOTLPTraces(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	now := time.Unix(1_792_000_000, 0)
	srv.now = func() time.Time { return now }
	h := srv.Handler()
	hdr := map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"}
	start := now.Add(-time.Minute).UnixNano()
	body := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"checkout"}},{"key":"host.name","value":{"stringValue":"web-1"}}]},
	  "scopeSpans":[{"spans":[
	    {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b174","name":"POST /cart","kind":2,
	     "startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"http.route","value":{"stringValue":"/cart"}}]},
	    {"traceId":"5b8efff798038103d269b633813fc60c","spanId":"aaaaaaaaaaaaaaaa","parentSpanId":"eee19b7ec3c1b174","name":"SELECT","kind":3,
	     "startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`, start, start+80e6, start+10e6, start+20e6)
	if rec := do(t, h, "POST", "/v1/traces", strings.NewReader(body), nil); rec.Code != 401 {
		t.Errorf("traces without key = %d, want 401", rec.Code)
	}
	if rec := do(t, h, "POST", "/otlp/v1/traces", strings.NewReader(body), hdr); rec.Code != 200 || rec.Body.String() != "{}\n" {
		t.Fatalf("export = %d %q", rec.Code, rec.Body)
	}

	rec := do(t, h, "GET", "/api/v1/traces?range=1h&q="+url.QueryEscape("http.route:/cart"), nil, nil)
	var list struct {
		Traces []tracestore.TraceRow `json:"traces"`
	}
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Traces) != 1 || list.Traces[0].Name != "POST /cart" || list.Traces[0].Spans != 2 || list.Traces[0].Duration != 80_000 {
		t.Errorf("traces = %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/v1/traces/5b8efff798038103d269b633813fc60c", nil, nil)
	var tr struct {
		Spans []model.Span `json:"spans"`
	}
	json.Unmarshal(rec.Body.Bytes(), &tr)
	if rec.Code != 200 || len(tr.Spans) != 2 || tr.Spans[1].Name != "SELECT" || tr.Spans[0].Host != "web-1" {
		t.Errorf("trace = %d %s", rec.Code, rec.Body)
	}
	rec = do(t, h, "GET", "/api/v1/services?range=1h&buckets=6", nil, nil)
	var sv struct {
		Services []tracestore.ServiceStat `json:"services"`
	}
	json.Unmarshal(rec.Body.Bytes(), &sv)
	if rec.Code != 200 || len(sv.Services) != 1 || sv.Services[0].Name != "checkout" || sv.Services[0].Requests != 1 || len(sv.Services[0].Trend) != 6 {
		t.Errorf("services = %d %s", rec.Code, rec.Body)
	}
	for path, code := range map[string]int{
		"/api/v1/traces/5b8efff798038103d269b633813fc60d": 404,
		"/api/v1/traces/nope":                             400,
		"/api/v1/traces?q=duration:%3Esoon":               400,
		"/api/v1/services?range=soon":                     400,
	} {
		if rec := do(t, h, "GET", path, nil, nil); rec.Code != code {
			t.Errorf("GET %s = %d, want %d", path, rec.Code, code)
		}
	}
}

func TestOTLPConcurrencyLimit(t *testing.T) {
	defer func(d time.Duration) { otlpWait = d }(otlpWait)
	otlpWait = 20 * time.Millisecond
	srv, _ := newTestServer(t, Config{})
	h := srv.Handler()
	key := map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"}
	empty := `{"resourceLogs":[]}`

	for range maxOTLPAtOnce { // every slot busy
		srv.otlpSlots <- struct{}{}
	}
	rec := do(t, h, "POST", "/v1/logs", strings.NewReader(empty), key)
	if rec.Code != 503 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("all slots busy = %d, want 503 with Retry-After", rec.Code)
	}
	<-srv.otlpSlots // one frees up
	if rec := do(t, h, "POST", "/v1/logs", strings.NewReader(empty), key); rec.Code != 200 {
		t.Errorf("a free slot = %d %s, want 200", rec.Code, rec.Body)
	}
	if len(srv.otlpSlots) != maxOTLPAtOnce-1 {
		t.Errorf("the request should give its slot back; %d busy", len(srv.otlpSlots))
	}
}
