package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/store"
)

func TestEventEndpoints(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	now := time.Unix(1_792_000_000, 0)
	srv.now = func() time.Time { return now }
	h := srv.Handler()
	key := map[string]string{"Authorization": "Bearer secret", "Content-Type": "application/json"}

	if rec := do(t, h, "POST", "/api/v1/events", strings.NewReader(`{"title":"x"}`), map[string]string{"Content-Type": "application/json"}); rec.Code != 401 {
		t.Errorf("event without key = %d", rec.Code)
	}
	rec := do(t, h, "POST", "/api/v1/events", strings.NewReader(`{"title":"api v42 deployed","ts":1791999900000,"tags":{"env":"prod"}}`), key)
	var e store.Event
	json.Unmarshal(rec.Body.Bytes(), &e)
	if rec.Code != 201 || e.Ts != 1_791_999_900 || e.Kind != "deploy" || e.ID == 0 {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	for _, bad := range []string{`{"title":""}`, `{"title":"x","kind":"restart"}`, `{"title":"x","host":"no spaces"}`} {
		if rec := do(t, h, "POST", "/api/v1/events", strings.NewReader(bad), key); rec.Code != 400 {
			t.Errorf("POST %s = %d %s", bad, rec.Code, rec.Body)
		}
	}

	// An app that reports a new service.version gets a deploy marker.
	export := func(version string) {
		t.Helper()
		start := now.Add(-time.Minute).UnixNano()
		body := fmt.Sprintf(`{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"checkout"}},
			{"key":"service.version","value":{"stringValue":%q}}]},
			"scopeSpans":[{"spans":[{"traceId":"5b8efff798038103d269b633813fc60c","spanId":"eee19b7ec3c1b17%d","name":"GET /","kind":2,
			"startTimeUnixNano":"%d","endTimeUnixNano":"%d"}]}]}]}`, version, len(version), start, start+1e6)
		if rec := do(t, h, "POST", "/v1/traces", strings.NewReader(body), key); rec.Code != 200 {
			t.Fatalf("export = %d %s", rec.Code, rec.Body)
		}
	}
	export("1.0")
	export("1.0.1")

	var list struct {
		Events []store.Event `json:"events"`
	}
	rec = do(t, h, "GET", "/api/v1/events?range=1h", nil, nil)
	json.Unmarshal(rec.Body.Bytes(), &list)
	if rec.Code != 200 || len(list.Events) != 2 || list.Events[1].Title != "checkout 1.0.1 deployed (was 1.0)" || !list.Events[1].Auto {
		t.Fatalf("events = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "DELETE", fmt.Sprintf("/api/v1/events/%d", e.ID), nil, nil); rec.Code != 204 {
		t.Errorf("delete = %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", fmt.Sprintf("/api/v1/events/%d", e.ID), nil, nil); rec.Code != 404 {
		t.Errorf("second delete = %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/v1/events?range=soon", nil, nil); rec.Code != 400 {
		t.Errorf("bad range = %d", rec.Code)
	}
}
