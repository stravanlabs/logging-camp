package server

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stravan-labs/logging-camp/internal/store"
)

func TestPins(t *testing.T) {
	srv, _ := newTestServer(t, Config{})
	h := srv.Handler()
	pin := func(body string, want int) store.Pin {
		t.Helper()
		rec := do(t, h, "POST", "/api/v1/pins", strings.NewReader(body), jsonHdr)
		var p store.Pin
		json.Unmarshal(rec.Body.Bytes(), &p)
		if rec.Code != want {
			t.Fatalf("pin %s = %d %s", body, rec.Code, rec.Body)
		}
		return p
	}
	cpu := pin(`{"title":"CPU by host","kind":"metric","params":{"metric":"cpu.usage_pct","by":"host","host":""}}`, 201)
	if len(cpu.Params) != 2 {
		t.Errorf("empty params kept: %v", cpu.Params)
	}
	// The same chart again is the same pin, whatever it's called.
	if again := pin(`{"title":"Another name","kind":"metric","params":{"by":"host","metric":"cpu.usage_pct"}}`, 200); again.ID != cpu.ID || again.Title != "CPU by host" {
		t.Errorf("re-pin = %+v", again)
	}
	pin(`{"title":"p95 by route","kind":"logstat","params":{"chart":"p95:duration_ms","by":"route"}}`, 201)
	for _, bad := range []string{
		`{"title":"x","kind":"panel","params":{}}`,
		`{"title":"","kind":"logs","params":{}}`,
		`{"title":"x","kind":"logs","params":{"Bad-Key":"1"}}`,
	} {
		if rec := do(t, h, "POST", "/api/v1/pins", strings.NewReader(bad), jsonHdr); rec.Code != 400 {
			t.Errorf("%s = %d", bad, rec.Code)
		}
	}

	var list struct{ Pins []store.Pin }
	json.Unmarshal(do(t, h, "GET", "/api/v1/pins", nil, nil).Body.Bytes(), &list)
	if len(list.Pins) != 2 || list.Pins[0].Kind != "metric" || list.Pins[1].Params["chart"] != "p95:duration_ms" {
		t.Fatalf("pins = %+v", list.Pins)
	}
	if rec := do(t, h, "DELETE", "/api/v1/pins/"+strconv.FormatInt(cpu.ID, 10), nil, nil); rec.Code != 204 {
		t.Errorf("unpin = %d", rec.Code)
	}
	if rec := do(t, h, "DELETE", "/api/v1/pins/"+strconv.FormatInt(cpu.ID, 10), nil, nil); rec.Code != 404 {
		t.Errorf("unpin again = %d", rec.Code)
	}

	for i := 1; i < store.MaxPins; i++ {
		pin(`{"title":"logs","kind":"logs","params":{"q":"n`+strconv.Itoa(i)+`"}}`, 201)
	}
	if rec := do(t, h, "POST", "/api/v1/pins", strings.NewReader(`{"title":"one too many","kind":"logs","params":{}}`), jsonHdr); rec.Code != 400 || !strings.Contains(rec.Body.String(), "unpin one first") {
		t.Errorf("past the limit = %d %s", rec.Code, rec.Body)
	}
}
