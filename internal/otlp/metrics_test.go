package otlp

import (
	"encoding/binary"
	"math"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

const t0 = uint64(1_792_000_000) * 1e9

func sec(s int) uint64 { return t0 + uint64(s)*1e9 }

func packed(vals ...uint64) []byte {
	var b []byte
	for _, v := range vals {
		b = binary.LittleEndian.AppendUint64(b, v)
	}
	return b
}

func doubles(fs ...float64) []byte {
	var b []byte
	for _, f := range fs {
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(f))
	}
	return b
}

// metricsRequest wraps metrics in one resource from host web-1.
func metricsRequest(metrics ...pb) []byte {
	resource := pb{}.
		msg(1, kv("host.name", strVal("web-1"))).
		msg(1, kv("service.name", strVal("checkout"))).
		msg(1, kv("deployment.environment.name", strVal("prod"))).
		msg(1, kv("k8s.pod.name", strVal("checkout-7d9f")))
	scope := pb{}.msg(1, pb{}.str(1, "app"))
	for _, m := range metrics {
		scope = scope.msg(2, m)
	}
	return pb{}.msg(1, pb{}.msg(1, resource).msg(2, scope))
}

// export builds the same five metrics at a time with the given totals.
func export(at int, start int, requests float64, hist []uint64, histSum float64, summaryCount uint64, summarySum float64) []byte {
	var count uint64
	for _, n := range hist {
		count += n
	}
	gauge := pb{}.str(1, "queue.depth").str(3, "{job}").msg(5, pb{}.
		msg(1, pb{}.fixed64(3, sec(at)).fixed64(6, 7).msg(7, kv("queue", strVal("emails")))))
	counter := pb{}.str(1, "http.server.requests").msg(7, pb{}.
		msg(1, pb{}.fixed64(2, sec(start)).fixed64(3, sec(at)).fixed64(4, math.Float64bits(requests))).
		varint(2, temporalityCumulative).varint(3, 1))
	upDown := pb{}.str(1, "db.connections").msg(7, pb{}.
		msg(1, pb{}.fixed64(2, sec(start)).fixed64(3, sec(at)).fixed64(6, 5)).
		varint(2, temporalityCumulative))
	histogram := pb{}.str(1, "http.server.request.duration").str(3, "s").msg(9, pb{}.
		msg(1, pb{}.fixed64(2, sec(start)).fixed64(3, sec(at)).fixed64(4, count).fixed64(5, math.Float64bits(histSum)).
			bytes(6, packed(hist...)).bytes(7, doubles(0.1, 0.5, 1)).
			msg(9, kv("http.route", strVal("/cart")))).
		varint(2, temporalityCumulative))
	summary := pb{}.str(1, "rpc.latency").str(3, "ms").msg(11, pb{}.
		msg(1, pb{}.fixed64(2, sec(start)).fixed64(3, sec(at)).fixed64(4, summaryCount).fixed64(5, math.Float64bits(summarySum)).
			msg(6, pb{}.fixed64(1, math.Float64bits(0.5)).fixed64(2, math.Float64bits(8))).
			msg(6, pb{}.fixed64(1, math.Float64bits(0.99)).fixed64(2, math.Float64bits(30)))))
	return metricsRequest(gauge, counter, upDown, histogram, summary)
}

// byName indexes points by metric name, failing on duplicates.
func byName(t *testing.T, ps []model.Payload) map[string]model.Point {
	t.Helper()
	out := map[string]model.Point{}
	for _, p := range ps {
		if p.Host != "web-1" {
			t.Errorf("host = %q", p.Host)
		}
		for _, pt := range p.Points {
			if _, dup := out[pt.Metric]; dup {
				t.Errorf("two %s points", pt.Metric)
			}
			out[pt.Metric] = pt
		}
	}
	return out
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestDecodeMetricsProto(t *testing.T) {
	c := NewMetricConverter()
	now := time.Unix(int64(t0/1e9), 0)

	// The first export has nothing to compare totals with: gauges and
	// summary quantiles only.
	ps, err := c.DecodeMetrics(export(10, 0, 100, []uint64{10, 0, 0, 0}, 0.5, 4, 40), "application/x-protobuf", now)
	if err != nil {
		t.Fatal(err)
	}
	got := byName(t, ps)
	want := map[string]float64{
		"queue.depth":             7,
		"db.connections":          5,
		"rpc.latency.p50_seconds": 0.008,
		"rpc.latency.p99_seconds": 0.03,
	}
	if len(got) != len(want) {
		t.Errorf("first export points = %v", got)
	}
	for name, v := range want {
		if !near(got[name].Value, v) {
			t.Errorf("%s = %v, want %v", name, got[name].Value, v)
		}
	}
	q := got["queue.depth"]
	if q.Ts != int64(t0/1e9)+10 || q.Tags["service"] != "checkout" || q.Tags["env"] != "prod" || q.Tags["queue"] != "emails" || len(q.Tags) != 3 {
		t.Errorf("gauge point = %+v", q)
	}

	// A minute later: 60 more requests, and 30 more timings.
	ps, err = c.DecodeMetrics(export(70, 0, 160, []uint64{10, 20, 10, 0}, 14, 10, 100), "application/x-protobuf", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got = byName(t, ps)
	want = map[string]float64{
		"queue.depth":                              7,
		"db.connections":                           5,
		"http.server.requests_per_s":               1,
		"http.server.request.duration.count_per_s": 0.5,
		"http.server.request.duration.avg_seconds": 0.45,
		"http.server.request.duration.p50_seconds": 0.4,
		"http.server.request.duration.p95_seconds": 0.925,
		"http.server.request.duration.p99_seconds": 0.985,
		"rpc.latency.p50_seconds":                  0.008,
		"rpc.latency.p99_seconds":                  0.03,
		"rpc.latency.count_per_s":                  0.1,
		"rpc.latency.avg_seconds":                  0.01,
	}
	if len(got) != len(want) {
		t.Errorf("second export points = %v", got)
	}
	for name, v := range want {
		if !near(got[name].Value, v) {
			t.Errorf("%s = %v, want %v", name, got[name].Value, v)
		}
	}
	if h := got["http.server.request.duration.p95_seconds"]; h.Tags["http.route"] != "/cart" {
		t.Errorf("histogram tags = %v", h.Tags)
	}

	// The app restarts: totals start again from a new start time. The
	// first export after that is skipped, not read as a negative rate.
	ps, _ = c.DecodeMetrics(export(130, 125, 10, []uint64{1, 0, 0, 0}, 0.05, 1, 10), "application/x-protobuf", now.Add(2*time.Minute))
	if got = byName(t, ps); got["http.server.requests_per_s"].Metric != "" || got["rpc.latency.count_per_s"].Metric != "" {
		t.Errorf("rate across a restart: %v", got)
	}
	ps, _ = c.DecodeMetrics(export(190, 125, 40, []uint64{1, 0, 0, 0}, 0.05, 1, 10), "application/x-protobuf", now.Add(3*time.Minute))
	if got = byName(t, ps); !near(got["http.server.requests_per_s"].Value, 0.5) || !near(got["http.server.request.duration.count_per_s"].Value, 0) {
		t.Errorf("after restart: %v", got)
	}
	if _, ok := got["http.server.request.duration.avg_seconds"]; ok {
		t.Error("avg of no requests")
	}

	// Series that stop reporting are forgotten after an hour.
	if len(c.last) == 0 {
		t.Fatal("no totals remembered")
	}
	c.DecodeMetrics(metricsRequest(), "application/x-protobuf", now.Add(2*time.Hour))
	if len(c.last) != 0 {
		t.Errorf("%d stale totals kept", len(c.last))
	}

	if _, err := c.DecodeMetrics([]byte{0x0a, 0xff}, "application/x-protobuf", now); err == nil {
		t.Error("truncated message accepted")
	}
}

func TestDecodeMetricsJSON(t *testing.T) {
	body := `{"resourceMetrics":[{"resource":{"attributes":[{"key":"host.name","value":{"stringValue":"web-1"}}]},
	  "scopeMetrics":[{"metrics":[
	    {"name":"system.cpu.utilization","unit":"1","gauge":{"dataPoints":[{"timeUnixNano":"1792000010000000000","asDouble":0.25}]}},
	    {"name":"jobs.duration","unit":"ms","histogram":{"aggregationTemporality":"AGGREGATION_TEMPORALITY_DELTA","dataPoints":[
	      {"startTimeUnixNano":"1792000000000000000","timeUnixNano":"1792000010000000000","count":"4","sum":400,"max":150,
	       "bucketCounts":["0","2","2"],"explicitBounds":[50,100]}]}},
	    {"name":"payload.size","unit":"By","exponentialHistogram":{"aggregationTemporality":1,"dataPoints":[
	      {"startTimeUnixNano":"1792000000000000000","timeUnixNano":"1792000010000000000","count":"4","sum":10,"scale":0,
	       "positive":{"offset":0,"bucketCounts":["2","2"]}}]}},
	    {"name":"bytes.sent","unit":"By","sum":{"aggregationTemporality":2,"isMonotonic":true,"dataPoints":[
	      {"startTimeUnixNano":"1792000000000000000","timeUnixNano":"1792000010000000000","asInt":"5000"}]}}
	  ]}]}]}`
	c := NewMetricConverter()
	ps, err := c.DecodeMetrics([]byte(body), "application/json", time.Unix(1_792_000_010, 0))
	if err != nil {
		t.Fatal(err)
	}
	got := byName(t, ps)
	want := map[string]float64{
		"system.cpu.utilization_pct": 25,
		"jobs.duration.count_per_s":  0.4,
		"jobs.duration.avg_seconds":  0.1,
		"jobs.duration.p50_seconds":  0.1,
		"jobs.duration.p95_seconds":  0.145,
		"jobs.duration.p99_seconds":  0.149,
		"payload.size.count_per_s":   0.4,
		"payload.size.avg_bytes":     2.5,
		"payload.size.p50_bytes":     2,
		"payload.size.p95_bytes":     3.8,
		"payload.size.p99_bytes":     3.96,
	}
	if len(got) != len(want) {
		t.Errorf("points = %v", got)
	}
	for name, v := range want {
		if !near(got[name].Value, v) {
			t.Errorf("%s = %v, want %v", name, got[name].Value, v)
		}
	}
	if p := got["system.cpu.utilization_pct"]; p.Ts != 1_792_000_010 || p.Tags != nil {
		t.Errorf("gauge = %+v", p)
	}

	if _, err := c.DecodeMetrics([]byte(`{"resourceMetrics":`), "application/json", time.Now()); err == nil {
		t.Error("bad JSON accepted")
	}
}

func TestQuantileName(t *testing.T) {
	for q, want := range map[float64]string{0: "min", 0.5: "p50", 0.95: "p95", 0.999: "p99_9", 1: "max", 0.9999: ""} {
		if got := quantileName(q); got != want {
			t.Errorf("quantileName(%v) = %q, want %q", q, got, want)
		}
	}
}

// SDKs default to wide buckets (0, 5, 10 … seconds) and send the smallest
// and largest values, which can grow from one export to the next.
func TestHistogramWideBuckets(t *testing.T) {
	export := func(at int, counts []uint64, sum, lo, hi float64) []byte {
		var n uint64
		for _, c := range counts {
			n += c
		}
		return metricsRequest(pb{}.str(1, "jobs.duration").str(3, "s").msg(9, pb{}.
			msg(1, pb{}.fixed64(2, sec(0)).fixed64(3, sec(at)).fixed64(4, n).fixed64(5, math.Float64bits(sum)).
				bytes(6, packed(counts...)).bytes(7, doubles(0, 5, 10)).
				fixed64(11, math.Float64bits(lo)).fixed64(12, math.Float64bits(hi))).
			varint(2, temporalityCumulative)))
	}
	c := NewMetricConverter()
	now := time.Unix(int64(t0/1e9), 0)
	c.DecodeMetrics(export(10, []uint64{0, 100, 0, 0}, 3, 0.01, 0.05), "", now)
	ps, err := c.DecodeMetrics(export(70, []uint64{0, 200, 0, 0}, 6, 0.01, 0.05), "", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	got := byName(t, ps)
	// Spread evenly over 10-50ms, not over 0-5s.
	if p := got["jobs.duration.p95_seconds"].Value; !near(p, 0.048) {
		t.Errorf("p95 = %v, want 0.048", p)
	}
	// A slow job lands past the last bound and raises the max; the next
	// export still compares with this one.
	c.DecodeMetrics(export(130, []uint64{0, 200, 0, 1}, 18, 0.01, 12), "", now.Add(2*time.Minute))
	ps, _ = c.DecodeMetrics(export(190, []uint64{0, 200, 0, 3}, 46, 0.01, 15), "", now.Add(3*time.Minute))
	got = byName(t, ps)
	if n := got["jobs.duration.count_per_s"].Value; !near(n, 2.0/60) {
		t.Errorf("count rate = %v after the max grew", n)
	}
	if p := got["jobs.duration.p50_seconds"].Value; !near(p, 12.5) {
		t.Errorf("p50 = %v, want 12.5 (between 10s and the 15s max)", p)
	}
}
