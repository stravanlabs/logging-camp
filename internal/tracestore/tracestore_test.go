package tracestore

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"github.com/stravanlabs/logging-camp/internal/model"
)

var now = time.Unix(1_792_000_000, 0).UTC()

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "traces"), 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func id(n int, width int) string { return fmt.Sprintf("%0*x", width, n) }

// request makes a trace: a checkout request that calls payments, which
// runs a query. ago is how long before now it started.
func request(n int, ago, dur time.Duration, failed bool) []model.Span {
	start := now.Add(-ago).UnixMicro()
	tid := id(n, 32)
	route := "/cart"
	if n%2 == 1 {
		route = "/checkout"
	}
	return []model.Span{
		{TraceID: tid, SpanID: id(n*10+1, 16), Service: "checkout", Host: "web-1", Name: "POST " + route, Kind: "server",
			Start: start, Duration: dur.Microseconds(), Error: failed, Status: map[bool]string{true: "card declined"}[failed],
			Attrs: map[string]string{"http.route": route, "http.status_code": map[bool]string{true: "502", false: "200"}[failed]}},
		{TraceID: tid, SpanID: id(n*10+2, 16), ParentID: id(n*10+1, 16), Service: "checkout", Name: "POST payments", Kind: "client",
			Start: start + 1000, Duration: dur.Microseconds() - 2000},
		{TraceID: tid, SpanID: id(n*10+3, 16), ParentID: id(n*10+2, 16), Service: "payments", Host: "pay-1", Name: "charge", Kind: "server",
			Start: start + 2000, Duration: dur.Microseconds() - 4000, Error: failed},
		{TraceID: tid, SpanID: id(n*10+4, 16), ParentID: id(n*10+3, 16), Service: "payments", Name: "SELECT cards", Kind: "client",
			Start: start + 3000, Duration: 500, Attrs: map[string]string{"db.statement": "SELECT * FROM cards WHERE password='hunter2'"}},
	}
}

func TestIngestAndTrace(t *testing.T) {
	s := open(t)
	s.Redactor = logparse.NewRedactor(nil)
	spans := request(1, time.Minute, 120*time.Millisecond, true)
	spans = append(spans,
		model.Span{TraceID: "nothex", SpanID: id(1, 16), Start: now.UnixMicro()},                            // bad ID
		model.Span{TraceID: id(2, 32), SpanID: id(1, 16), Start: now.Add(-30 * 24 * time.Hour).UnixMicro()}, // too old
		model.Span{TraceID: id(2, 32), SpanID: id(2, 16), Start: now.Add(time.Hour).UnixMicro()},            // future
	)
	n, err := s.Ingest(spans, now)
	if err != nil || n != 4 {
		t.Fatalf("ingest = %d, %v", n, err)
	}
	// Sent again, as a retrying exporter would: kept once.
	if n, _ := s.Ingest(request(1, time.Minute, 120*time.Millisecond, true), now); n != 0 {
		t.Errorf("duplicate spans stored: %d", n)
	}
	got, err := s.Trace(id(1, 32))
	if err != nil || len(got) != 4 {
		t.Fatalf("trace = %d spans, %v", len(got), err)
	}
	if got[0].Name != "POST /checkout" || got[0].Attrs["http.route"] != "/checkout" || !got[0].Error || got[0].Status != "card declined" {
		t.Errorf("root = %+v", got[0])
	}
	if got[3].Attrs["db.statement"] != "SELECT * FROM cards WHERE password='[redacted]'" {
		t.Errorf("statement not masked: %q", got[3].Attrs["db.statement"])
	}
	if got, _ := s.Trace(id(9, 32)); len(got) != 0 {
		t.Errorf("unknown trace = %v", got)
	}
	if _, err := s.Trace("x"); err == nil {
		t.Error("bad trace ID accepted")
	}
}

func TestSearchAndServices(t *testing.T) {
	s := open(t)
	// 20 requests over the last 20 minutes: every fifth fails, and
	// /checkout ones are slower.
	for i := 0; i < 20; i++ {
		dur := time.Duration(20+i) * time.Millisecond
		if i%2 == 1 {
			dur += 200 * time.Millisecond
		}
		if _, err := s.Ingest(request(i, time.Duration(20-i)*time.Minute, dur, i%5 == 0), now); err != nil {
			t.Fatal(err)
		}
	}
	q := Query{From: now.Add(-time.Hour).UnixMilli(), To: now.UnixMilli() + 1, Limit: 100}
	search := func(text string, slowest bool) []TraceRow {
		t.Helper()
		q := q
		q.Text, q.Slowest = text, slowest
		rows, err := s.Search(q)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		return rows
	}
	all := search("", false)
	if len(all) != 20 || all[0].TraceID != id(19, 32) || all[0].Service != "checkout" || all[0].Spans != 4 || len(all[0].Services) != 2 {
		t.Fatalf("all = %d rows, first %+v", len(all), all[0])
	}
	if all[0].Attrs["http.route"] != "/checkout" || all[0].Events != nil {
		t.Errorf("row = %+v", all[0])
	}
	for text, want := range map[string]int{
		"status:error":                   4,
		"-status:error":                  16,
		"duration:>200ms":                10,
		"duration:<=30ms":                8, // payments' part of a request is 4ms shorter: i = 0, 2 … 14
		"http.route:/check*":             10,
		"http.status_code:>=500":         4,
		"http.status_code:200,502":       20,
		"service:payments":               20,
		"service:payments name:charge":   20,
		"declined":                       4,
		"DECLINED -http.route:/checkout": 2,
		"db.statement:*":                 0, // only on a client span; entries are what's listed
		`name:"POST /cart"`:              10,
		"trace_id:" + id(3, 32):          1,
		"host:web-*":                     20,
		"kind:client":                    0,
	} {
		if got := search(text, false); len(got) != want {
			t.Errorf("%q = %d rows, want %d", text, len(got), want)
		}
	}
	if rows := search("service:payments", false); rows[0].Service != "payments" || rows[0].Name != "charge" {
		t.Errorf("payments row = %+v", rows[0])
	}
	if rows := search("", true); rows[0].TraceID != id(19, 32) || rows[1].TraceID != id(17, 32) {
		t.Errorf("slowest = %s, %s", rows[0].TraceID, rows[1].TraceID)
	}
	for _, bad := range []string{"duration:>soon", "status:maybe", "http.status_code:>abc"} {
		if err := Check(Query{Text: bad}); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}

	stats, err := s.Services(q, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 2 {
		t.Fatalf("services = %+v", stats)
	}
	c := stats[0]
	if c.Name != "checkout" || c.Requests != 20 || c.Errors != 4 || len(c.Operations) != 2 {
		t.Errorf("checkout = %+v", c)
	}
	// Durations are 20-39ms and 221-239ms: the median is the slowest of the
	// fast half, near 38ms, and p95 is near the top.
	if c.P50 < 36_000 || c.P50 > 41_000 || c.P95 < 225_000 || c.P95 > 245_000 {
		t.Errorf("checkout p50 = %d, p95 = %d", c.P50, c.P95)
	}
	if sum(c.Trend) != 20 || sum(c.ErrorTrend) != 4 || len(c.Trend) != 4 {
		t.Errorf("trend = %v, errors %v", c.Trend, c.ErrorTrend)
	}
	if op := c.Operations[0]; op.Name != "POST /cart" && op.Name != "POST /checkout" || op.Requests != 10 {
		t.Errorf("operation = %+v", op)
	}
	q.Text = "http.route:/cart"
	if stats, _ := s.Services(q, 4); len(stats) != 1 || stats[0].Requests != 10 {
		t.Errorf("filtered services = %+v", stats)
	}
}

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// A clean-up with nothing to delete must not wait for a running query,
// because every save and new query would wait behind it.
func TestPruneDoesNotWaitForQueries(t *testing.T) {
	s := open(t)
	if _, err := s.Ingest(request(1, time.Minute, 10*time.Millisecond, false), now); err != nil {
		t.Fatal(err)
	}
	s.mu.RLock() // held by a query for as long as it runs
	defer s.mu.RUnlock()
	done := make(chan []string, 1)
	go func() {
		removed, _ := s.Prune(now, 1<<40)
		done <- removed
	}()
	select {
	case removed := <-done:
		if len(removed) != 0 {
			t.Errorf("removed %v", removed)
		}
	case <-time.After(5 * time.Second):
		t.Error("the clean-up waited for a query")
	}
}

func TestPrune(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traces")
	s, err := Open(dir, 2*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for d := 0; d < 4; d++ {
		at := now.Add(-time.Duration(d) * 24 * time.Hour)
		if _, err := s.Ingest(request(d, time.Duration(d)*24*time.Hour, 10*time.Millisecond, false), at); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := s.Prune(now, 0)
	if err != nil || len(removed) != 1 {
		t.Fatalf("removed = %v, %v", removed, err)
	}
	s.Close()
	// Files left on disk open again.
	files, _ := os.ReadDir(dir)
	s, err = Open(dir, 2*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(s.days) != 3 || len(files) < 3 {
		t.Errorf("days = %d, files = %d", len(s.days), len(files))
	}
	if got, _ := s.Trace(id(1, 32)); len(got) != 4 {
		t.Errorf("trace from yesterday = %d spans", len(got))
	}
}

func TestSpanNamesMasked(t *testing.T) {
	s := open(t)
	s.Redactor = logparse.NewRedactor(nil)
	sp := model.Span{TraceID: id(7, 32), SpanID: id(7, 16), Service: "web", Name: "GET /reset?token=abc123", Start: now.UnixMicro(),
		Events: []model.SpanEvent{{Time: now.UnixMicro(), Name: "retry with password=hunter2"}}}
	if n, err := s.Ingest([]model.Span{sp}, now); err != nil || n != 1 {
		t.Fatalf("ingest = %d, %v", n, err)
	}
	got, err := s.Trace(id(7, 32))
	if err != nil || len(got) != 1 {
		t.Fatalf("trace = %d spans, %v", len(got), err)
	}
	if got[0].Name != "GET /reset?token=[redacted]" || got[0].Events[0].Name != "retry with password=[redacted]" {
		t.Errorf("names not masked: %q, %q", got[0].Name, got[0].Events[0].Name)
	}
}
