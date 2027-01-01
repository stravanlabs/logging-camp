package logstore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/stravanlabs/logging-camp/internal/logparse"
)

// Every line belongs to a pattern: its message with the numbers, IDs, times
// and addresses taken out, plus its request when it has one (see
// logparse.Pattern). Patterns turn ten thousand near-identical lines into
// one row with a count, and show what's new.

// PatternName is how a pattern ID appears in the API and the search box.
func PatternName(id uint32) string { return fmt.Sprintf("%08x", id) }

// ParsePattern reads a name made by PatternName.
func ParsePattern(s string) (uint32, error) {
	id, err := strconv.ParseUint(s, 16, 32)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("%w: pattern:%s isn't a pattern ID", ErrInvalid, s)
	}
	return uint32(id), nil
}

func joinNums[T int | int64 | uint32](ids []T) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(int64(id), 10)
	}
	return strings.Join(parts, ",")
}

// patternCounts gathers one write's patterns for the patterns table.
type patternCounts map[uint32]*patternCount

type patternCount struct {
	template    string
	n           int
	first, last int64
}

func (pc patternCounts) add(id uint32, template string, ts int64) {
	c := pc[id]
	if c == nil {
		pc[id] = &patternCount{template: template, n: 1, first: ts, last: ts}
		return
	}
	c.n++
	c.first, c.last = min(c.first, ts), max(c.last, ts)
}

func (pc patternCounts) save(tx *sql.Tx) error {
	for id, c := range pc {
		if _, err := tx.Exec(`INSERT INTO patterns (id, template, lines, first, last) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET lines = lines + excluded.lines, first = min(first, excluded.first), last = max(last, excluded.last)`,
			id, c.template, c.n, c.first, c.last); err != nil {
			return err
		}
	}
	return nil
}

// PatternStat is one group of similar lines.
type PatternStat struct {
	ID       string `json:"id"`
	Template string `json:"template"`
	Count    int    `json:"count"`
	Level    string `json:"level"`  // the most common level among its lines
	Errors   int    `json:"errors"` // lines at error and warn level
	Warnings int    `json:"warnings"`
	First    int64  `json:"first"` // its oldest and newest line in the range, ms
	Last     int64  `json:"last"`
	// FirstSeen is its oldest line in any stored day. New means that was
	// inside the range, and enough older logs exist to compare with.
	FirstSeen int64  `json:"first_seen"`
	New       bool   `json:"new"`
	Sample    string `json:"sample"` // the newest line's first line
	Trend     []int  `json:"trend"`  // counts across the range, oldest first
}

type PatternResult struct {
	Patterns []PatternStat `json:"patterns"`
	Lines    int           `json:"lines"`  // matching lines
	Groups   int           `json:"groups"` // patterns among them
	Since    int64         `json:"since"`  // the oldest stored line, ms
}

type patternAgg struct {
	count       int
	levels      [5]int // lines per level, following Levels
	first, last int64
	newest      int64 // the newest line's global ID
	firstSeen   int64

	// Lines per bucket across the range. While they're all in one bucket,
	// it's only noted here, since a messy range can have a great many
	// patterns with a line or two each.
	bucket int64
	trend  []int
}

// add counts n lines in bucket b of the trend.
func (a *patternAgg) add(n int, b int64, buckets int) {
	if a.count == 0 {
		a.bucket = b
	}
	if a.trend == nil && b != a.bucket {
		a.trend = make([]int, buckets)
		a.trend[a.bucket] = a.count
	}
	if a.trend != nil {
		a.trend[b] += n
	}
	a.count += n
}

// Patterns groups matching lines by pattern, most common first, with a
// trend of trendBuckets counts across the range for each of the top limit.
func (s *Store) Patterns(q Query, limit, trendBuckets int) (PatternResult, error) {
	limit = min(max(limit, 1), 200)
	trendBuckets = min(max(trendBuckets, 1), 120)
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q)
	if err != nil {
		return PatternResult{}, err
	}
	res := PatternResult{Patterns: []PatternStat{}}
	aggs := map[uint32]*patternAgg{}
	step := (q.To - q.From + int64(trendBuckets) - 1) / int64(trendBuckets)
	// Each row counts lines of one pattern and level from some time on, for
	// width milliseconds. Totals need buckets of a minute or more.
	for _, p := range s.parts(q, c, step >= minuteMs) {
		sel, args, width := `SELECT ? + (ts - ?) / ? * ?, pattern, level, count(*), min(ts), max(ts), max(id)
			FROM lines WHERE `+p.clause+` AND pattern != 0 GROUP BY 1, 2, 3`, append([]any{q.From, q.From, step, step}, p.args...), int64(1)
		if p.totals {
			sel, args, width = `SELECT minute * 60000, pattern, level, lines, first, last, newest FROM totals WHERE `+p.clause, p.args, minuteMs
		}
		rows, err := p.d.db.Query(sel, args...)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var at, first, last, newest int64
			var id uint32
			var level, n int
			if err := rows.Scan(&at, &id, &level, &n, &first, &last, &newest); err != nil {
				rows.Close()
				return res, err
			}
			a := aggs[id]
			if a == nil {
				a = &patternAgg{first: first, last: last}
				aggs[id] = a
			}
			// A minute that two buckets share is split between them in
			// proportion, so the trend stays smooth.
			b := (at - q.From) / step
			if next := q.From + (b+1)*step; next < at+width {
				before := int(int64(n) * (next - at) / width)
				a.add(before, b, trendBuckets)
				a.add(n-before, b+1, trendBuckets)
			} else {
				a.add(n, b, trendBuckets)
			}
			if level >= 0 && level < len(Levels) {
				a.levels[level] += n
			}
			a.first, a.last = min(a.first, first), max(a.last, last)
			a.newest = max(a.newest, p.d.num*idSpan+newest)
			res.Lines += n
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return res, err
		}
	}
	res.Groups = len(aggs)

	ids := make([]uint32, 0, len(aggs))
	for id := range aggs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		a, b := aggs[ids[i]], aggs[ids[j]]
		if a.count != b.count {
			return a.count > b.count
		}
		if a.last != b.last {
			return a.last > b.last
		}
		return ids[i] < ids[j]
	})
	if len(ids) > limit {
		ids = ids[:limit]
	}
	if len(ids) == 0 {
		return res, nil
	}
	in := joinNums(ids)

	// When each pattern first appeared, in any stored day, and the oldest
	// stored line, to tell what's new.
	res.Since = q.From
	for _, d := range s.days {
		var oldest sql.NullInt64
		d.db.QueryRow(`SELECT min(ts) FROM lines`).Scan(&oldest)
		if oldest.Valid {
			res.Since = min(res.Since, oldest.Int64)
		}
		rows, err := d.db.Query(`SELECT id, first FROM patterns WHERE id IN (` + in + `)`)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var id uint32
			var first int64
			if rows.Scan(&id, &first) == nil {
				if a := aggs[id]; a != nil && (a.firstSeen == 0 || first < a.firstSeen) {
					a.firstSeen = first
				}
			}
		}
		rows.Close()
	}

	// "New" means unseen before the range, which only says something when
	// there's history to compare with: as long as the range, up to a day.
	baseline := min(q.To-q.From, dayMs)

	for _, id := range ids {
		a := aggs[id]
		if a.trend == nil {
			a.trend = make([]int, trendBuckets)
			a.trend[a.bucket] = a.count
		}
		common := 0
		for i, c := range a.levels {
			if c > a.levels[common] {
				common = i
			}
		}
		st := PatternStat{
			ID: PatternName(id), Count: a.count, Level: levelName(common), First: a.first, Last: a.last,
			Errors: a.levels[levelNum(logparse.Error)], Warnings: a.levels[levelNum(logparse.Warn)],
			FirstSeen: a.firstSeen, Trend: a.trend,
		}
		st.New = a.firstSeen >= q.From && res.Since <= q.From-baseline
		db := s.days[a.newest/idSpan].db
		db.QueryRow(`SELECT template FROM patterns WHERE id = ?`, id).Scan(&st.Template)
		db.QueryRow(`SELECT message FROM lines WHERE id = ?`, a.newest%idSpan).Scan(&st.Sample)
		st.Sample, _, _ = strings.Cut(st.Sample, "\n")
		if len(st.Sample) > 500 {
			st.Sample = strings.ToValidUTF8(st.Sample[:500], "")
		}
		res.Patterns = append(res.Patterns, st)
	}
	return res, nil
}

// groupOldLines gives patterns to lines stored before patterns existed, a
// batch at a time so writers aren't held up for long.
func (s *Store) groupOldLines() {
	for {
		select {
		case <-s.stop:
			return
		default:
		}
		more, err := s.groupBatch(2000)
		if err != nil || !more {
			return
		}
	}
}

func (s *Store) groupBatch(n int) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.daysIn(0, 1<<62) {
		if !d.ungrouped {
			continue
		}
		rows, err := d.db.Query(`SELECT id, ts, message, attrs FROM lines WHERE pattern = 0 LIMIT ?`, n)
		if err != nil {
			return false, err
		}
		type line struct {
			id, ts     int64
			msg, attrs string
		}
		var batch []line
		for rows.Next() {
			var l line
			if err := rows.Scan(&l.id, &l.ts, &l.msg, &l.attrs); err != nil {
				rows.Close()
				return false, err
			}
			batch = append(batch, l)
		}
		rows.Close()
		if len(batch) == 0 {
			d.ungrouped = false
			continue
		}
		tx, err := d.db.Begin()
		if err != nil {
			return false, err
		}
		groups := patternCounts{}
		for _, l := range batch {
			var attrs map[string]string
			if l.attrs != "" {
				_ = json.Unmarshal([]byte(l.attrs), &attrs)
			}
			tpl := logparse.Pattern(l.msg, attrs)
			id := logparse.PatternID(tpl)
			if _, err := tx.Exec(`UPDATE lines SET pattern = ? WHERE id = ?`, id, l.id); err != nil {
				tx.Rollback()
				return false, err
			}
			groups.add(id, tpl, l.ts)
		}
		if err := groups.save(tx); err != nil {
			tx.Rollback()
			return false, err
		}
		return true, tx.Commit()
	}
	return false, nil
}
