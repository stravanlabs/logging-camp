package tracestore

import (
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// The trace search box works like the logs one:
//
//	service:checkout          the span's service, name, host or kind
//	name:"GET /cart"
//	status:error              only failures; status:ok for the rest
//	duration:>500ms           >, >=, < and <= compare durations
//	http.route:/cart/*        an attribute equals a value; * matches anything
//	http.status_code:500,502  any of these values
//	http.status_code:>=500    numbers compare too
//	user.id:*                 the attribute is present
//	-http.route:/health*      leave these out
//	timeout                   text in the name, error or attributes
type Query struct {
	From, To int64 // unix ms
	Text     string
	Slowest  bool // longest first, instead of newest
	Limit    int
}

var fieldTerm = regexp.MustCompile(`^([A-Za-z_@][\w.@/-]*):(.+)$`)

var columns = map[string]string{"service": "service", "name": "name", "host": "host", "kind": "kind", "trace_id": "trace_id"}

type term struct {
	text           string
	phrase, negate bool
}

// splitTerms splits search text on spaces, keeping "quoted parts" whole.
func splitTerms(s string) []term {
	var out []term
	rs := []rune(s)
	for i := 0; i < len(rs) && len(out) < 20; {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		var t term
		if rs[i] == '-' && i+1 < len(rs) && !unicode.IsSpace(rs[i+1]) {
			t.negate = true
			i++
		}
		if rs[i] == '"' {
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				j++
			}
			t.text, t.phrase = string(rs[i+1:min(j, len(rs))]), true
			i = j + 1
		} else {
			j, quoted := i, false
			for j < len(rs) && (quoted || !unicode.IsSpace(rs[j])) {
				if rs[j] == '"' {
					quoted = !quoted
				}
				j++
			}
			t.text = string(rs[i:j])
			i = j
		}
		if t.text != "" {
			out = append(out, t)
		}
	}
	return out
}

func splitValues(raw string) []string {
	if strings.HasPrefix(raw, `"`) {
		return []string{strings.Trim(raw, `"`)}
	}
	var out []string
	for _, v := range strings.Split(raw, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

var comparison = regexp.MustCompile(`^(>=|<=|>|<)(.+)$`)

// parseDuration reads 500ms, 1.5s or 2m; a bare number is milliseconds.
func parseDuration(s string) (int64, error) {
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(n * 1000), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%w: duration:%s needs a time like 500ms or 2s", ErrInvalid, s)
	}
	return d.Microseconds(), nil
}

// compile turns the search into a WHERE clause over spans.
func compile(q Query) (string, []any, error) {
	conds := []string{"start >= ?", "start < ?"}
	args := []any{q.From * 1000, q.To * 1000}
	add := func(negate bool, cond string, a ...any) {
		if negate {
			cond = "NOT (" + cond + ")"
		}
		conds = append(conds, cond)
		args = append(args, a...)
	}
	for _, t := range splitTerms(q.Text) {
		m := fieldTerm.FindStringSubmatch(t.text)
		if t.phrase || m == nil || strings.HasPrefix(m[2], "//") {
			p := "%" + likeEscape(t.text) + "%"
			add(t.negate, `name LIKE ? ESCAPE '\' OR status LIKE ? ESCAPE '\' OR attrs LIKE ? ESCAPE '\'`, p, p, p)
			continue
		}
		key, raw := m[1], m[2]
		switch {
		case key == "status" || key == "error":
			switch strings.ToLower(raw) {
			case "error", "true", "failed":
				add(t.negate, "error = 1")
			case "ok", "false":
				add(t.negate, "error = 0")
			default:
				return "", nil, fmt.Errorf("%w: status:%s: use status:error or status:ok", ErrInvalid, raw)
			}
		case key == "duration":
			op, v := ">=", raw
			if c := comparison.FindStringSubmatch(raw); c != nil {
				op, v = c[1], c[2]
			}
			us, err := parseDuration(v)
			if err != nil {
				return "", nil, err
			}
			add(t.negate, "duration "+op+" ?", us)
		case columns[key] != "":
			var ors []string
			var a []any
			for _, v := range splitValues(raw) {
				if strings.Contains(v, "*") {
					ors, a = append(ors, columns[key]+" GLOB ?"), append(a, v)
				} else {
					ors, a = append(ors, columns[key]+" = ?"), append(a, v)
				}
			}
			if len(ors) > 0 {
				add(t.negate, strings.Join(ors, " OR "), a...)
			}
		default:
			path := `'$."` + key + `"'`
			val := "json_extract(attrs, " + path + ")"
			if raw == "*" {
				add(t.negate, "json_type(attrs, "+path+") IS NOT NULL")
				continue
			}
			if c := comparison.FindStringSubmatch(raw); c != nil {
				n, err := strconv.ParseFloat(c[2], 64)
				if err != nil {
					return "", nil, fmt.Errorf("%w: %s:%s needs a number", ErrInvalid, key, raw)
				}
				add(t.negate, val+" IS NOT NULL AND CAST("+val+" AS REAL) "+c[1]+" ?", n)
				continue
			}
			var ors []string
			var a []any
			for _, v := range splitValues(raw) {
				if strings.Contains(v, "*") {
					ors, a = append(ors, val+" GLOB ?"), append(a, v)
				} else {
					ors, a = append(ors, val+" = ?"), append(a, v)
				}
			}
			if len(ors) > 0 {
				add(t.negate, strings.Join(ors, " OR "), a...)
			}
		}
	}
	return "(" + strings.Join(conds, ") AND (") + ")", args, nil
}

// Check reports whether a search is valid.
func Check(q Query) error {
	_, _, err := compile(q)
	return err
}

// TraceRow is one request in the trace list: the span where it entered
// the first service it reached, plus what the whole trace holds.
type TraceRow struct {
	model.Span
	Spans    int      `json:"spans"`
	Errors   int      `json:"errors"` // spans in the trace that failed
	Services []string `json:"services"`
}

// Search lists requests matching q, newest or slowest first.
func (s *Store) Search(q Query) ([]TraceRow, error) {
	limit := min(max(q.Limit, 1), 500)
	clause, args, err := compile(q)
	if err != nil {
		return nil, err
	}
	order := "start DESC"
	if q.Slowest {
		order = "duration DESC"
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	days := s.daysIn(q.From, q.To)
	// A trace can enter several services; it's listed once, by the first.
	byTrace := map[string]model.Span{}
	for _, db := range days {
		rows, err := db.Query(`SELECT `+spanCols+` FROM spans WHERE entry = 1 AND `+clause+` ORDER BY `+order+` LIMIT ?`,
			append(args, limit*3)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			sp, err := scanSpan(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			sp.Events = nil
			if cur, ok := byTrace[sp.TraceID]; !ok || sp.Start < cur.Start {
				byTrace[sp.TraceID] = sp
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if !q.Slowest && len(byTrace) >= limit {
			break // older days can't make the newest cut
		}
	}
	out := make([]TraceRow, 0, len(byTrace))
	for _, sp := range byTrace {
		out = append(out, TraceRow{Span: sp})
	}
	sort.Slice(out, func(i, j int) bool {
		if q.Slowest && out[i].Duration != out[j].Duration {
			return out[i].Duration > out[j].Duration
		}
		return out[i].Start > out[j].Start
	})
	if len(out) > limit {
		out = out[:limit]
	}
	if len(out) == 0 {
		return out, nil
	}

	ids := make([]any, len(out))
	at := map[string]int{}
	for i, r := range out {
		ids[i] = r.TraceID
		at[r.TraceID] = i
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	services := make([]map[string]bool, len(out))
	for _, db := range s.daysIn(0, 1<<62) {
		rows, err := db.Query(`SELECT trace_id, service, count(*), sum(error) FROM spans WHERE trace_id IN (`+in+`) GROUP BY 1, 2`, ids...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, svc string
			var n, errs int
			if rows.Scan(&id, &svc, &n, &errs) != nil {
				continue
			}
			i := at[id]
			out[i].Spans += n
			out[i].Errors += errs
			if services[i] == nil {
				services[i] = map[string]bool{}
			}
			services[i][svc] = true
		}
		rows.Close()
	}
	for i := range out {
		for svc := range services[i] {
			out[i].Services = append(out[i].Services, svc)
		}
		sort.Strings(out[i].Services)
	}
	return out, nil
}

// OpStat is how one kind of request did: rate, errors and duration (RED).
type OpStat struct {
	Name     string `json:"name"`
	Requests int    `json:"requests"`
	Errors   int    `json:"errors"`
	P50      int64  `json:"p50"` // microseconds
	P95      int64  `json:"p95"`
	P99      int64  `json:"p99"`

	buckets map[int]int
}

// ServiceStat is one service's requests across the range, with a trend
// and its busiest operations.
type ServiceStat struct {
	OpStat
	Trend      []int    `json:"trend"` // requests per step, oldest first
	ErrorTrend []int    `json:"error_trend"`
	Operations []OpStat `json:"operations"`

	ops map[string]*OpStat
}

func (o *OpStat) add(bucket, n, errs int) {
	if o.buckets == nil {
		o.buckets = map[int]int{}
	}
	o.buckets[bucket] += n
	o.Requests += n
	o.Errors += errs
}

func (o *OpStat) percentiles() {
	keys := make([]int, 0, len(o.buckets))
	for b := range o.buckets {
		keys = append(keys, b)
	}
	sort.Ints(keys)
	at := func(q float64) int64 {
		target, cum := q*float64(o.Requests), 0
		for _, b := range keys {
			cum += o.buckets[b]
			if float64(cum) >= target {
				return bucketValue(b)
			}
		}
		return 0
	}
	if len(keys) > 0 {
		o.P50, o.P95, o.P99 = at(0.5), at(0.95), at(0.99)
	}
}

// Services sums up the requests each service handled, busiest first. The
// search narrows which requests count.
func (s *Store) Services(q Query, trendBuckets int) ([]ServiceStat, error) {
	trendBuckets = min(max(trendBuckets, 1), 120)
	clause, args, err := compile(q)
	if err != nil {
		return nil, err
	}
	from, to := q.From*1000, q.To*1000
	step := max((to-from+int64(trendBuckets)-1)/int64(trendBuckets), 1)
	s.mu.RLock()
	defer s.mu.RUnlock()
	stats := map[string]*ServiceStat{}
	get := func(svc string) *ServiceStat {
		st := stats[svc]
		if st == nil {
			st = &ServiceStat{OpStat: OpStat{Name: svc}, Trend: make([]int, trendBuckets), ErrorTrend: make([]int, trendBuckets), ops: map[string]*OpStat{}}
			stats[svc] = st
		}
		return st
	}
	for _, db := range s.daysIn(q.From, q.To) {
		if err := eachRow(db, `SELECT service, name, bucket, count(*), sum(error) FROM spans WHERE entry = 1 AND `+clause+` GROUP BY 1, 2, 3`, args, func(rows *sql.Rows) error {
			var svc, name string
			var b, n, errs int
			if err := rows.Scan(&svc, &name, &b, &n, &errs); err != nil {
				return err
			}
			st := get(svc)
			st.add(b, n, errs)
			op := st.ops[name]
			if op == nil {
				op = &OpStat{Name: name}
				st.ops[name] = op
			}
			op.add(b, n, errs)
			return nil
		}); err != nil {
			return nil, err
		}
		if err := eachRow(db, `SELECT service, (start - ?) / ?, count(*), sum(error) FROM spans WHERE entry = 1 AND `+clause+` GROUP BY 1, 2`,
			append([]any{from, step}, args...), func(rows *sql.Rows) error {
				var svc string
				var b int64
				var n, errs int
				if err := rows.Scan(&svc, &b, &n, &errs); err != nil {
					return err
				}
				if b >= 0 && b < int64(trendBuckets) {
					st := get(svc)
					st.Trend[b] += n
					st.ErrorTrend[b] += errs
				}
				return nil
			}); err != nil {
			return nil, err
		}
	}
	out := make([]ServiceStat, 0, len(stats))
	for _, st := range stats {
		st.percentiles()
		for _, op := range st.ops {
			op.percentiles()
			st.Operations = append(st.Operations, *op)
		}
		sort.Slice(st.Operations, func(i, j int) bool {
			a, b := st.Operations[i], st.Operations[j]
			if a.Requests != b.Requests {
				return a.Requests > b.Requests
			}
			return a.Name < b.Name
		})
		if len(st.Operations) > 50 {
			st.Operations = st.Operations[:50]
		}
		out = append(out, *st)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

func eachRow(db *sql.DB, query string, args []any, fn func(*sql.Rows) error) error {
	rows, err := db.Query(query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}
