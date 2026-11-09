package logstore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/logparse"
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

func joinNums(ids []uint32) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatUint(uint64(id), 10)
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
	day         *day // holds the newest line
	newestID    int64
	firstSeen   int64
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
	type dayClause struct {
		d      *day
		clause string
		args   []any
	}
	var matched []dayClause
	for _, d := range s.daysIn(q.From, q.To) {
		clause, args, ok := d.where(q, c)
		if !ok {
			continue
		}
		clause += " AND pattern != 0"
		matched = append(matched, dayClause{d, clause, args})
		rows, err := d.db.Query(`SELECT pattern, count(*), min(ts), max(ts), max(id),
			sum(level = 0), sum(level = 1), sum(level = 2), sum(level = 3), sum(level = 4)
			FROM lines WHERE `+clause+` GROUP BY pattern`, args...)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var id uint32
			var n int
			var first, last, newest int64
			var lv [5]int
			if err := rows.Scan(&id, &n, &first, &last, &newest, &lv[0], &lv[1], &lv[2], &lv[3], &lv[4]); err != nil {
				rows.Close()
				return res, err
			}
			res.Lines += n
			a := aggs[id]
			if a == nil {
				a = &patternAgg{first: first, last: last, day: d, newestID: newest}
				aggs[id] = a
			}
			a.count += n
			for i, c := range lv {
				a.levels[i] += c
			}
			a.first = min(a.first, first)
			if last > a.last {
				a.last, a.day, a.newestID = last, d, newest
			}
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
		return a.last > b.last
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
	step := (q.To - q.From + int64(trendBuckets) - 1) / int64(trendBuckets)
	trends := map[uint32][]int{}
	for _, id := range ids {
		trends[id] = make([]int, trendBuckets)
	}
	for _, m := range matched {
		rows, err := m.d.db.Query(`SELECT pattern, (ts - ?) / ?, count(*) FROM lines WHERE `+m.clause+` AND pattern IN (`+in+`) GROUP BY 1, 2`,
			append([]any{q.From, step}, m.args...)...)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			var id uint32
			var b int64
			var n int
			if rows.Scan(&id, &b, &n) == nil && b >= 0 && b < int64(trendBuckets) {
				trends[id][b] += n
			}
		}
		rows.Close()
	}

	for _, id := range ids {
		a := aggs[id]
		common := 0
		for i, c := range a.levels {
			if c > a.levels[common] {
				common = i
			}
		}
		st := PatternStat{
			ID: PatternName(id), Count: a.count, Level: levelName(common), First: a.first, Last: a.last,
			Errors: a.levels[levelNum(logparse.Error)], Warnings: a.levels[levelNum(logparse.Warn)],
			FirstSeen: a.firstSeen, Trend: trends[id],
		}
		st.New = a.firstSeen >= q.From && res.Since <= q.From-baseline
		a.day.db.QueryRow(`SELECT template FROM patterns WHERE id = ?`, id).Scan(&st.Template)
		a.day.db.QueryRow(`SELECT message FROM lines WHERE id = ?`, a.newestID).Scan(&st.Sample)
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
	defer s.wg.Done()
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
