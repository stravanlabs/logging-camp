package logstore

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Stats charts a number found in log lines, such as p95 of response_time_ms,
// or simply counts lines, optionally split by a field such as route_name.
// It needs no setup: any field that holds numbers can be charted.

// StatFns are the ways a field can be summed up per time bucket.
var StatFns = []string{"count", "avg", "sum", "min", "max", "p50", "p90", "p95", "p99"}

// StatQuery is a log search plus what to chart from its lines.
type StatQuery struct {
	Query
	Fn    string // one of StatFns
	Field string // the number to chart; count needs none
	By    string // a field, tag, host, source or level to split by; optional
	Step  int64  // bucket width in milliseconds
}

// StatSeries is one line on the chart: one value of By, or every line.
type StatSeries struct {
	Group  string     `json:"group"`
	Lines  int        `json:"lines"`  // lines counted, across the range
	Points []*float64 `json:"points"` // one per bucket, nil where it had no lines
}

// StatResult holds the busiest series, at most maxGroups of them.
type StatResult struct {
	From   int64        `json:"from"` // the first bucket's start, ms
	Step   int64        `json:"step"`
	Series []StatSeries `json:"series"`
	Groups int          `json:"groups"` // distinct values of By, up to maxTracked
}

// maxTracked caps how many values of By are added up. Splitting by
// something like a request ID would otherwise hold every line in memory.
const maxTracked = 1000

// statBase is the width of a percentile bin: values within 5% of each
// other share one, so percentiles come from a GROUP BY instead of sorting
// every value.
var statBase = math.Log(1.05)

type statCell struct {
	n             int
	sum, min, max float64
	bins          []statBin // for percentiles
}

type statBin struct {
	n   int
	avg float64
}

func (c *statCell) add(n int, sum, lo, hi float64) {
	if c.n == 0 || lo < c.min {
		c.min = lo
	}
	if c.n == 0 || hi > c.max {
		c.max = hi
	}
	c.n += n
	c.sum += sum
}

// value sums up a cell with fn.
func (c *statCell) value(fn string) float64 {
	switch fn {
	case "count":
		return float64(c.n)
	case "sum":
		return c.sum
	case "min":
		return c.min
	case "max":
		return c.max
	case "avg":
		return c.sum / float64(c.n)
	}
	p, _ := strconv.ParseFloat(strings.TrimPrefix(fn, "p"), 64)
	sort.Slice(c.bins, func(i, j int) bool { return c.bins[i].avg < c.bins[j].avg })
	want := p / 100 * float64(c.n)
	seen := 0
	for _, b := range c.bins {
		seen += b.n
		if float64(seen) >= want {
			return b.avg
		}
	}
	return c.max
}

// Stats sums up q's lines per bucket of q.Step, for at most maxGroups
// series.
func (s *Store) Stats(q StatQuery, maxGroups int) (StatResult, error) {
	pct := strings.HasPrefix(q.Fn, "p")
	if !validFn(q.Fn) {
		return StatResult{}, fmt.Errorf("%w: chart %q isn't one of %s", ErrInvalid, q.Fn, strings.Join(StatFns, ", "))
	}
	if q.Fn != "count" && q.Field == "" {
		return StatResult{}, fmt.Errorf("%w: %s needs a field to chart", ErrInvalid, q.Fn)
	}
	step := q.Step
	from := q.From - q.From%step
	n := (q.To - from + step - 1) / step
	if n <= 0 || n > 2000 {
		return StatResult{}, fmt.Errorf("%w: too many buckets", ErrInvalid)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q.Query)
	if err != nil {
		return StatResult{}, err
	}
	cells := map[string][]statCell{} // group -> one cell per bucket
	totals := map[string]int{}
	for _, d := range s.daysIn(q.From, q.To) {
		clause, args, ok := d.where(q.Query, c)
		if !ok {
			continue
		}
		d.mu.RLock()
		var valKeys, byKeys []string
		if q.Field != "" {
			valKeys = d.fieldKeys(q.Field)
		}
		if q.By != "" {
			byKeys = d.fieldKeys(q.By)
		}
		streams := make(map[int64]*Stream, len(d.byID))
		for id, st := range d.byID {
			streams[id] = st
		}
		d.mu.RUnlock()
		if q.Field != "" && len(valKeys) == 0 {
			continue // no line that day has the field
		}

		// The value, and the group when it's a line field.
		jsonOf := func(keys []string, args *[]any) string {
			var cols []string
			for _, k := range keys {
				cols = append(cols, `json_extract(iif(attrs = '', '{}', attrs), ?)`)
				*args = append(*args, `$."`+k+`"`)
			}
			switch len(cols) {
			case 0:
				return "NULL"
			case 1:
				return cols[0]
			}
			return "coalesce(" + strings.Join(cols, ", ") + ")"
		}
		var inner []any
		inner = append(inner, from, step)
		group := "''"
		switch q.By {
		case "", "host", "source":
		case "level":
			group = "level"
		default:
			group = jsonOf(byKeys, &inner)
		}
		raw := "1"
		if q.Field != "" {
			raw = jsonOf(valKeys, &inner)
		}
		inner = append(inner, args...)
		bin := "0"
		if pct {
			bin = fmt.Sprintf("CASE WHEN v > 0 THEN CAST(floor(ln(v) / %v) AS INT) END", statBase)
		}
		rows, err := d.db.Query(`SELECT b, stream, g, `+bin+` AS bin, count(*), sum(v), min(v), max(v) FROM (
				SELECT b, stream, g, CAST(raw AS REAL) AS v FROM (
					SELECT (ts - ?) / ? AS b, stream, `+group+` AS g, `+raw+` AS raw FROM lines WHERE `+clause+`
				) WHERE raw IS NOT NULL AND raw GLOB '[-+.0-9]*'
			) GROUP BY b, stream, g, bin`, inner...)
		if err != nil {
			return StatResult{}, err
		}
		for rows.Next() {
			var b, stream int64
			var g any
			var cnt int
			var bn *int64
			var sum, lo, hi float64
			if err := rows.Scan(&b, &stream, &g, &bn, &cnt, &sum, &lo, &hi); err != nil {
				rows.Close()
				return StatResult{}, err
			}
			if b < 0 || b >= n {
				continue
			}
			key := groupName(q.By, g, streams[stream])
			if key == "\x00" {
				continue // the line has no value to split by
			}
			row := cells[key]
			if row == nil {
				if len(cells) >= maxTracked {
					continue
				}
				row = make([]statCell, n)
				cells[key] = row
			}
			row[b].add(cnt, sum, lo, hi)
			if pct {
				row[b].bins = append(row[b].bins, statBin{cnt, sum / float64(cnt)})
			}
			totals[key] += cnt
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return StatResult{}, err
		}
	}

	res := StatResult{From: from, Step: step, Series: []StatSeries{}, Groups: len(cells)}
	keys := make([]string, 0, len(cells))
	for k := range cells {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if totals[keys[i]] != totals[keys[j]] {
			return totals[keys[i]] > totals[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if len(keys) > maxGroups {
		keys = keys[:maxGroups]
	}
	for _, k := range keys {
		sr := StatSeries{Group: k, Lines: totals[k], Points: make([]*float64, n)}
		for i := range cells[k] {
			if cell := &cells[k][i]; cell.n > 0 {
				v := cell.value(q.Fn)
				sr.Points[i] = &v
			}
		}
		res.Series = append(res.Series, sr)
	}
	return res, nil
}

func validFn(fn string) bool {
	for _, f := range StatFns {
		if f == fn {
			return true
		}
	}
	return false
}

// groupName is the series a row belongs to. A line field wins; a tag,
// host or source comes from the line's stream. "\x00" means the line has
// nothing to split by.
func groupName(by string, g any, st *Stream) string {
	switch by {
	case "":
		return ""
	case "level":
		if n, ok := g.(int64); ok {
			if name := levelName(int(n)); name != "" {
				return name
			}
		}
		return "other"
	case "host", "source":
		if st == nil {
			return "\x00"
		}
		if by == "host" {
			return st.Host
		}
		return st.Source
	}
	switch x := g.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	if st != nil {
		if v, ok := st.Tags[by]; ok {
			return v
		}
	}
	return "\x00"
}
