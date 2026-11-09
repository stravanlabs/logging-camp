package otlp

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// OpenTelemetry metrics become Logging Camp points:
//
//   - A gauge, or a sum that can go down, is stored as is.
//   - A counter (a sum that only goes up) becomes a per-second rate, named
//     with a _per_s suffix.
//   - A histogram becomes .count_per_s, .avg, .p50, .p95 and .p99, worked
//     out from the requests in each interval.
//   - A summary becomes its quantiles, plus .count_per_s and .avg.
//
// Units become name suffixes the dashboard understands: durations in
// seconds (_seconds), sizes in bytes (_bytes), and utilization in percent
// (_pct).

const (
	kindGauge = iota
	kindSum
	kindHistogram
	kindExpHistogram
	kindSummary
)

const (
	temporalityDelta      = 1
	temporalityCumulative = 2
)

type resourceMetrics struct {
	attrs   map[string]any
	metrics []metric
}

type metric struct {
	name, unit  string
	kind        int
	monotonic   bool
	temporality int
	points      []dataPoint
}

type dataPoint struct {
	attrs       map[string]any
	start, time uint64 // unix nanoseconds

	value float64 // gauges and sums

	count                uint64 // histograms and summaries
	sum                  float64
	hasMin, hasMax       bool
	min, max             float64
	buckets              []bucket     // histograms, lowest first
	quantiles            [][2]float64 // summaries: quantile, value
	expScale             int32
	expZero              uint64
	expPos, expNeg       []uint64
	expPosOff, expNegOff int32
}

// bucket counts the values in (lo, hi].
type bucket struct {
	lo, hi float64
	n      uint64
}

// MetricConverter turns OTLP metric exports into points. Counters and
// histograms usually arrive as running totals, so it remembers each
// series' last total to work out what happened since.
type MetricConverter struct {
	mu   sync.Mutex
	last map[string]*total
}

type total struct {
	start, time uint64
	value       float64
	count       uint64
	sum         float64
	buckets     []bucket
	seen        time.Time
}

func NewMetricConverter() *MetricConverter {
	return &MetricConverter{last: map[string]*total{}}
}

// DecodeMetrics reads an ExportMetricsServiceRequest, in protobuf or (with
// a JSON content type) OTLP/JSON, and returns one payload per host.
func (c *MetricConverter) DecodeMetrics(body []byte, contentType string, now time.Time) ([]model.Payload, error) {
	var rms []resourceMetrics
	var err error
	if strings.Contains(contentType, "json") {
		rms, err = decodeMetricsJSON(body)
	} else {
		rms, err = newDecoder().decodeMetricsProto(body)
	}
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	byHost := map[string]*model.Payload{}
	var order []string
	for _, rm := range rms {
		host := hostName(rm.attrs)
		p := byHost[host]
		if p == nil {
			p = &model.Payload{Host: host}
			byHost[host] = p
			order = append(order, host)
		}
		base := map[string]string{}
		for attr, tag := range metricResourceTags {
			if v := str(rm.attrs[attr]); v != "" {
				base[tag] = v
			}
		}
		for _, m := range rm.metrics {
			p.Points = append(p.Points, c.convert(host, base, m, now)...)
		}
	}
	// Forget series that stopped reporting an hour ago.
	for k, t := range c.last {
		if now.Sub(t.seen) > time.Hour {
			delete(c.last, k)
		}
	}
	out := make([]model.Payload, 0, len(order))
	for _, h := range order {
		if len(byHost[h].Points) > 0 {
			out = append(out, *byHost[h])
		}
	}
	return out, nil
}

// metricResourceTags are the resource attributes kept as tags on every
// point. Pods and instance IDs are left out: they'd start a new series on
// every deploy.
var metricResourceTags = map[string]string{
	"service.name":                "service",
	"service.namespace":           "service_namespace",
	"deployment.environment.name": "env",
	"deployment.environment":      "env",
	"k8s.namespace.name":          "namespace",
}

func (c *MetricConverter) convert(host string, base map[string]string, m metric, now time.Time) []model.Point {
	name := metricName(m.name)
	if name == "" {
		return nil
	}
	scale, suffix := unitScale(m.name, m.unit)
	var out []model.Point
	emit := func(metric string, ts uint64, v float64, tags map[string]string) {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return
		}
		out = append(out, model.Point{Metric: metric, Ts: int64(ts / 1e9), Value: v, Tags: tags})
	}
	for _, dp := range m.points {
		tags := pointTags(base, dp.attrs)
		key := host + "\x00" + name + "\x00" + model.FormatTags(tags)
		ts := dp.time
		if ts == 0 {
			ts = uint64(now.UnixNano())
		}
		switch {
		case m.kind == kindGauge || (m.kind == kindSum && !m.monotonic):
			emit(withSuffix(name, suffix), ts, dp.value*scale, tags)
		case m.kind == kindSum:
			if d, secs, ok := c.delta(key, m.temporality, dp, now); ok {
				emit(withSuffix(name, suffix)+"_per_s", ts, d.value*scale/secs, tags)
			}
		case m.kind == kindHistogram || m.kind == kindExpHistogram || m.kind == kindSummary:
			if m.kind == kindExpHistogram {
				dp.buckets = expBuckets(dp)
			}
			if m.kind == kindSummary {
				for _, qv := range dp.quantiles {
					if label := quantileName(qv[0]); label != "" {
						emit(name+"."+label+suffix, ts, qv[1]*scale, tags)
					}
				}
			}
			temporality := m.temporality
			if m.kind == kindSummary {
				temporality = temporalityCumulative // summaries always count from the start
			}
			d, secs, ok := c.delta(key, temporality, dp, now)
			if !ok {
				continue
			}
			emit(name+".count_per_s", ts, float64(d.count)/secs, tags)
			if d.count > 0 {
				emit(name+".avg"+suffix, ts, d.sum/float64(d.count)*scale, tags)
				if m.kind != kindSummary && len(d.buckets) > 0 {
					for _, q := range []float64{0.5, 0.95, 0.99} {
						emit(name+"."+quantileName(q)+suffix, ts, percentile(narrow(d.buckets, dp), d.count, q)*scale, tags)
					}
				}
			}
		}
	}
	return out
}

// delta works out what a point added since the last one: the point itself
// for delta temporality, or the change in the running total. ok is false
// for a series' first total, or after a restart, when there's nothing to
// compare with yet.
func (c *MetricConverter) delta(key string, temporality int, dp dataPoint, now time.Time) (d total, secs float64, ok bool) {
	cur := total{start: dp.start, time: dp.time, value: dp.value, count: dp.count, sum: dp.sum, buckets: dp.buckets, seen: now}
	if temporality == temporalityDelta {
		if dp.start == 0 || dp.time <= dp.start {
			return d, 0, false
		}
		return cur, float64(dp.time-dp.start) / 1e9, true
	}
	prev := c.last[key]
	c.last[key] = &cur
	if prev == nil || dp.time <= prev.time || (dp.start != 0 && dp.start != prev.start) ||
		dp.value < prev.value || dp.count < prev.count {
		return d, 0, false
	}
	d = total{value: dp.value - prev.value, count: dp.count - prev.count, sum: dp.sum - prev.sum}
	if len(dp.buckets) > 0 {
		was := map[float64]uint64{}
		for _, b := range prev.buckets {
			was[b.hi] = b.n
		}
		for _, b := range dp.buckets {
			if b.n < was[b.hi] {
				return d, 0, false
			}
			d.buckets = append(d.buckets, bucket{b.lo, b.hi, b.n - was[b.hi]})
			delete(was, b.hi)
		}
		for _, n := range was {
			if n > 0 {
				return d, 0, false // the buckets changed, as when an exponential histogram rescales
			}
		}
	}
	return d, float64(dp.time-prev.time) / 1e9, true
}

// percentile estimates a quantile from bucket counts, assuming values are
// spread evenly within each bucket.
func percentile(buckets []bucket, count uint64, q float64) float64 {
	target := q * float64(count)
	var cum float64
	for _, b := range buckets {
		n := float64(b.n)
		if n == 0 || cum+n < target {
			cum += n
			continue
		}
		lo, hi := b.lo, b.hi
		switch {
		case math.IsInf(lo, -1):
			return hi
		case math.IsInf(hi, 1):
			return lo
		}
		return lo + (target-cum)/n*(hi-lo)
	}
	if len(buckets) > 0 {
		last := buckets[len(buckets)-1]
		if math.IsInf(last.hi, 1) {
			return last.lo
		}
		return last.hi
	}
	return 0
}

// explicitBuckets pairs counts with their bounds: bucket i holds values in
// (bounds[i-1], bounds[i]], with open ends at either side. The bounds stay
// the same from one export to the next, so totals can be compared.
func explicitBuckets(counts []uint64, bounds []float64) []bucket {
	if len(counts) == 0 || len(counts) != len(bounds)+1 {
		return nil
	}
	out := make([]bucket, len(counts))
	for i, n := range counts {
		lo, hi := math.Inf(-1), math.Inf(1)
		if i > 0 {
			lo = bounds[i-1]
		} else if bounds[0] > 0 {
			lo = 0 // durations and sizes start at zero
		}
		if i < len(bounds) {
			hi = bounds[i]
		}
		out[i] = bucket{lo, hi, n}
	}
	return out
}

// narrow fits buckets inside the smallest and largest values seen, when
// the exporter sends them. SDK default buckets are wide (0 to 5 seconds,
// say), and this keeps percentiles of fast requests from landing mid-way.
func narrow(bs []bucket, dp dataPoint) []bucket {
	if !dp.hasMin && !dp.hasMax {
		return bs
	}
	out := make([]bucket, len(bs))
	for i, b := range bs {
		if dp.hasMin {
			b.lo, b.hi = math.Max(b.lo, dp.min), math.Max(b.hi, dp.min)
		}
		if dp.hasMax {
			b.lo, b.hi = math.Min(b.lo, dp.max), math.Min(b.hi, dp.max)
		}
		out[i] = b
	}
	return out
}

// expBuckets lays out an exponential histogram's buckets: at scale s,
// bucket i holds values in (base^i, base^(i+1)] where base = 2^(2^-s).
func expBuckets(dp dataPoint) []bucket {
	base := math.Pow(2, math.Pow(2, -float64(dp.expScale)))
	var out []bucket
	for i := len(dp.expNeg) - 1; i >= 0; i-- {
		idx := float64(int(dp.expNegOff) + i)
		out = append(out, bucket{-math.Pow(base, idx+1), -math.Pow(base, idx), dp.expNeg[i]})
	}
	if dp.expZero > 0 {
		out = append(out, bucket{0, 0, dp.expZero})
	}
	for i, n := range dp.expPos {
		idx := float64(int(dp.expPosOff) + i)
		out = append(out, bucket{math.Pow(base, idx), math.Pow(base, idx+1), n})
	}
	return out
}

func quantileName(q float64) string {
	switch q {
	case 0:
		return "min"
	case 1:
		return "max"
	}
	// p50, p95, p99_9; finer quantiles are skipped.
	p := math.Round(q*1000) / 10
	if math.Abs(p-q*100) > 1e-9 || p <= 0 || p >= 100 {
		return ""
	}
	return "p" + strings.ReplaceAll(strconv.FormatFloat(p, 'f', -1, 64), ".", "_")
}

// unitScale says how to convert a metric's values and which suffix tells
// the dashboard its unit.
func unitScale(name, unit string) (float64, string) {
	switch unit {
	case "s":
		return 1, "_seconds"
	case "ms":
		return 1e-3, "_seconds"
	case "us":
		return 1e-6, "_seconds"
	case "ns":
		return 1e-9, "_seconds"
	case "By":
		return 1, "_bytes"
	case "KiBy":
		return 1024, "_bytes"
	case "MiBy":
		return 1 << 20, "_bytes"
	case "1":
		if strings.HasSuffix(name, "utilization") {
			return 100, "_pct"
		}
	case "%":
		return 1, "_pct"
	}
	return 1, ""
}

func withSuffix(name, suffix string) string {
	if suffix == "" || strings.HasSuffix(name, suffix) {
		return name
	}
	return name + suffix
}

// metricName keeps a metric name usable: letters, digits and . _ - / :.
func metricName(n string) string {
	n = strings.Map(func(r rune) rune {
		if r == '.' || r == '_' || r == '-' || r == '/' || r == ':' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '_'
	}, n)
	if len(n) > 150 {
		n = n[:150]
	}
	if !model.ValidName(n) {
		return ""
	}
	return n
}

// pointTags are the resource tags plus the point's own attributes, as many
// as fit.
func pointTags(base map[string]string, attrs map[string]any) map[string]string {
	tags := make(map[string]string, len(base)+len(attrs))
	for k, v := range base {
		tags[k] = v
	}
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if len(tags) >= 20 {
			break
		}
		v := str(attrs[k])
		if name := metricName(k); name != "" && v != "" && len(v) <= 200 {
			tags[name] = v
		}
	}
	if len(tags) == 0 {
		return nil
	}
	return tags
}

// ---------- protobuf ----------

func (d *decoder) decodeMetricsProto(b []byte) ([]resourceMetrics, error) {
	var out []resourceMetrics
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		if num != 1 || wire != 2 {
			return nil
		}
		rm := resourceMetrics{attrs: map[string]any{}}
		err := d.fields(data, func(num, wire int, _ uint64, data []byte) error {
			switch {
			case num == 1 && wire == 2: // Resource
				return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
					if num == 1 && wire == 2 {
						return d.protoKV(data, rm.attrs, 0)
					}
					return nil
				})
			case num == 2 && wire == 2: // ScopeMetrics
				return d.fields(data, func(num, wire int, _ uint64, data []byte) error {
					if num != 2 || wire != 2 {
						return nil
					}
					m, err := d.protoMetric(data)
					rm.metrics = append(rm.metrics, m)
					return err
				})
			}
			return nil
		})
		out = append(out, rm)
		return err
	})
	return out, err
}

func (d *decoder) protoMetric(b []byte) (metric, error) {
	var m metric
	err := d.fields(b, func(num, wire int, _ uint64, data []byte) error {
		switch num {
		case 1:
			m.name = string(data)
		case 3:
			m.unit = string(data)
		case 5, 7, 9, 10, 11:
			m.kind = map[int]int{5: kindGauge, 7: kindSum, 9: kindHistogram, 10: kindExpHistogram, 11: kindSummary}[num]
			return d.fields(data, func(f, wire int, n uint64, data []byte) error {
				switch {
				case f == 1 && wire == 2:
					dp, err := d.protoPoint(m.kind, data)
					m.points = append(m.points, dp)
					return err
				case f == 2 && wire == 0:
					m.temporality = int(n)
				case f == 3 && wire == 0 && m.kind == kindSum:
					m.monotonic = n != 0
				}
				return nil
			})
		}
		return nil
	})
	return m, err
}

func (d *decoder) protoPoint(kind int, b []byte) (dataPoint, error) {
	dp := dataPoint{attrs: map[string]any{}}
	var counts []uint64
	var bounds []float64
	// Field numbers differ between the point types.
	attrsField := map[int]int{kindGauge: 7, kindSum: 7, kindHistogram: 9, kindExpHistogram: 1, kindSummary: 7}[kind]
	err := d.fields(b, func(num, wire int, n uint64, data []byte) error {
		switch {
		case num == attrsField && wire == 2:
			return d.protoKV(data, dp.attrs, 0)
		case num == 2:
			dp.start = n
		case num == 3:
			dp.time = n
		}
		switch kind {
		case kindGauge, kindSum:
			switch num {
			case 4:
				dp.value = math.Float64frombits(n)
			case 6:
				dp.value = float64(int64(n))
			}
		case kindHistogram:
			switch num {
			case 4:
				dp.count = n
			case 5:
				dp.sum = math.Float64frombits(n)
			case 6:
				counts = appendFixed64(counts, wire, n, data)
			case 7:
				for _, u := range appendFixed64(nil, wire, n, data) {
					bounds = append(bounds, math.Float64frombits(u))
				}
			case 11:
				dp.min, dp.hasMin = math.Float64frombits(n), true
			case 12:
				dp.max, dp.hasMax = math.Float64frombits(n), true
			}
		case kindExpHistogram:
			switch num {
			case 4:
				dp.count = n
			case 5:
				dp.sum = math.Float64frombits(n)
			case 6:
				dp.expScale = unzigzag(n)
			case 7:
				dp.expZero = n
			case 8, 9:
				var off int32
				var cs []uint64
				err := d.fields(data, func(f, wire int, n uint64, data []byte) error {
					switch {
					case f == 1:
						off = unzigzag(n)
					case f == 2 && wire == 0:
						cs = append(cs, n)
					case f == 2 && wire == 2:
						for len(data) > 0 {
							v, k := binary.Uvarint(data)
							if k <= 0 {
								return ErrBad
							}
							cs, data = append(cs, v), data[k:]
						}
					}
					return nil
				})
				if num == 8 {
					dp.expPosOff, dp.expPos = off, cs
				} else {
					dp.expNegOff, dp.expNeg = off, cs
				}
				return err
			case 12:
				dp.min, dp.hasMin = math.Float64frombits(n), true
			case 13:
				dp.max, dp.hasMax = math.Float64frombits(n), true
			}
		case kindSummary:
			switch num {
			case 4:
				dp.count = n
			case 5:
				dp.sum = math.Float64frombits(n)
			case 6:
				var qv [2]float64
				err := d.fields(data, func(f, _ int, n uint64, _ []byte) error {
					if f == 1 || f == 2 {
						qv[f-1] = math.Float64frombits(n)
					}
					return nil
				})
				dp.quantiles = append(dp.quantiles, qv)
				return err
			}
		}
		return nil
	})
	if kind == kindHistogram {
		dp.buckets = explicitBuckets(counts, bounds)
	}
	return dp, err
}

// appendFixed64 reads a repeated fixed64 or double field, packed or not.
func appendFixed64(out []uint64, wire int, n uint64, data []byte) []uint64 {
	if wire == 1 {
		return append(out, n)
	}
	for len(data) >= 8 {
		out = append(out, binary.LittleEndian.Uint64(data))
		data = data[8:]
	}
	return out
}

func unzigzag(n uint64) int32 { return int32(int64(n>>1) ^ -int64(n&1)) }

// ---------- JSON ----------

type jsonMetricsRequest struct {
	ResourceMetrics []struct {
		Resource struct {
			Attributes []jsonKV `json:"attributes"`
		} `json:"resource"`
		ScopeMetrics []struct {
			Metrics []jsonMetric `json:"metrics"`
		} `json:"scopeMetrics"`
	} `json:"resourceMetrics"`
}

type jsonMetric struct {
	Name  string `json:"name"`
	Unit  string `json:"unit"`
	Gauge *struct {
		DataPoints []jsonPoint `json:"dataPoints"`
	} `json:"gauge"`
	Sum *struct {
		DataPoints  []jsonPoint `json:"dataPoints"`
		Temporality jsonEnum    `json:"aggregationTemporality"`
		IsMonotonic bool        `json:"isMonotonic"`
	} `json:"sum"`
	Histogram *struct {
		DataPoints  []jsonPoint `json:"dataPoints"`
		Temporality jsonEnum    `json:"aggregationTemporality"`
	} `json:"histogram"`
	ExponentialHistogram *struct {
		DataPoints  []jsonPoint `json:"dataPoints"`
		Temporality jsonEnum    `json:"aggregationTemporality"`
	} `json:"exponentialHistogram"`
	Summary *struct {
		DataPoints []jsonPoint `json:"dataPoints"`
	} `json:"summary"`
}

type jsonPoint struct {
	Attributes     []jsonKV  `json:"attributes"`
	Start          flexInt   `json:"startTimeUnixNano"`
	Time           flexInt   `json:"timeUnixNano"`
	AsDouble       *float64  `json:"asDouble"`
	AsInt          *flexInt  `json:"asInt"`
	Count          flexInt   `json:"count"`
	Sum            *float64  `json:"sum"`
	Min            *float64  `json:"min"`
	Max            *float64  `json:"max"`
	BucketCounts   []flexInt `json:"bucketCounts"`
	ExplicitBounds []float64 `json:"explicitBounds"`
	Scale          int32     `json:"scale"`
	ZeroCount      flexInt   `json:"zeroCount"`
	Positive       *jsonExp  `json:"positive"`
	Negative       *jsonExp  `json:"negative"`
	QuantileValues []struct {
		Quantile float64 `json:"quantile"`
		Value    float64 `json:"value"`
	} `json:"quantileValues"`
}

type jsonExp struct {
	Offset       int32     `json:"offset"`
	BucketCounts []flexInt `json:"bucketCounts"`
}

func decodeMetricsJSON(b []byte) ([]resourceMetrics, error) {
	if err := checkJSONSize(b); err != nil {
		return nil, err
	}
	var req jsonMetricsRequest
	if err := json.Unmarshal(b, &req); err != nil {
		return nil, errors.Join(ErrBad, err)
	}
	var out []resourceMetrics
	for _, rm := range req.ResourceMetrics {
		r := resourceMetrics{attrs: kvMap(rm.Resource.Attributes)}
		for _, sm := range rm.ScopeMetrics {
			for _, jm := range sm.Metrics {
				m := metric{name: jm.Name, unit: jm.Unit}
				var pts []jsonPoint
				switch {
				case jm.Gauge != nil:
					m.kind, pts = kindGauge, jm.Gauge.DataPoints
				case jm.Sum != nil:
					m.kind, pts, m.temporality, m.monotonic = kindSum, jm.Sum.DataPoints, int(jm.Sum.Temporality), jm.Sum.IsMonotonic
				case jm.Histogram != nil:
					m.kind, pts, m.temporality = kindHistogram, jm.Histogram.DataPoints, int(jm.Histogram.Temporality)
				case jm.ExponentialHistogram != nil:
					m.kind, pts, m.temporality = kindExpHistogram, jm.ExponentialHistogram.DataPoints, int(jm.ExponentialHistogram.Temporality)
				case jm.Summary != nil:
					m.kind, pts = kindSummary, jm.Summary.DataPoints
				default:
					continue
				}
				for _, jp := range pts {
					m.points = append(m.points, jp.point(m.kind))
				}
				r.metrics = append(r.metrics, m)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func (jp jsonPoint) point(kind int) dataPoint {
	dp := dataPoint{attrs: kvMap(jp.Attributes), start: uint64(jp.Start), time: uint64(jp.Time), count: uint64(jp.Count)}
	switch {
	case jp.AsDouble != nil:
		dp.value = *jp.AsDouble
	case jp.AsInt != nil:
		dp.value = float64(int64(*jp.AsInt))
	}
	if jp.Sum != nil {
		dp.sum = *jp.Sum
	}
	if jp.Min != nil {
		dp.min, dp.hasMin = *jp.Min, true
	}
	if jp.Max != nil {
		dp.max, dp.hasMax = *jp.Max, true
	}
	counts := func(fs []flexInt) []uint64 {
		out := make([]uint64, len(fs))
		for i, f := range fs {
			out[i] = uint64(f)
		}
		return out
	}
	switch kind {
	case kindHistogram:
		dp.buckets = explicitBuckets(counts(jp.BucketCounts), jp.ExplicitBounds)
	case kindExpHistogram:
		dp.expScale, dp.expZero = jp.Scale, uint64(jp.ZeroCount)
		if jp.Positive != nil {
			dp.expPosOff, dp.expPos = jp.Positive.Offset, counts(jp.Positive.BucketCounts)
		}
		if jp.Negative != nil {
			dp.expNegOff, dp.expNeg = jp.Negative.Offset, counts(jp.Negative.BucketCounts)
		}
	case kindSummary:
		for _, qv := range jp.QuantileValues {
			dp.quantiles = append(dp.quantiles, [2]float64{qv.Quantile, qv.Value})
		}
	}
	return dp
}
