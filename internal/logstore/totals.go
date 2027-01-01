package logstore

import (
	"database/sql"
	"strings"
	"time"
)

// Charts and pattern lists count lines, and reading every line to count it
// gets slow as a day fills up. So each day file also keeps running totals:
// one row per minute, pattern and level, for each stream and for all
// streams together. They're written in the same transaction as the lines.
//
// Totals answer any query that picks lines by time, stream, level and
// pattern. A search for text or a line's own fields still reads lines, and
// so do the parts of a range that don't cover a whole minute. Totals still
// help a text search, by telling which line IDs the range can hold.
//
// The totals always cover every line up to some ID, which is the largest
// "newest" among them. Files from before totals start at zero, and a file
// that an older version has added to stops short. countOldLines catches
// both up in the background, and until then queries read lines.

const minuteMs = 60_000

// allStreams is the stream ID of the rows that cover every stream. Real
// IDs start at 1.
const allStreams = 0

const totalsSchema = `
CREATE TABLE IF NOT EXISTS totals (
	stream  INTEGER NOT NULL, -- 0 for all streams together
	minute  INTEGER NOT NULL, -- unix minutes
	pattern INTEGER NOT NULL,
	level   INTEGER NOT NULL,
	lines   INTEGER NOT NULL,
	first   INTEGER NOT NULL, -- the oldest and newest times, ms
	last    INTEGER NOT NULL,
	oldest  INTEGER NOT NULL, -- the smallest and largest line IDs
	newest  INTEGER NOT NULL,
	PRIMARY KEY (stream, minute, pattern, level)
) WITHOUT ROWID;
`

type totalKey struct {
	stream, minute int64
	pattern        uint32
	level          int
}

type total struct {
	lines          int
	first, last    int64
	oldest, newest int64
}

// lineTotals gathers one write's lines for the totals table.
type lineTotals map[totalKey]*total

func (lt lineTotals) add(stream, ts int64, level int, pattern uint32, id int64) {
	for _, st := range [2]int64{stream, allStreams} {
		k := totalKey{st, ts / minuteMs, pattern, level}
		t := lt[k]
		if t == nil {
			lt[k] = &total{lines: 1, first: ts, last: ts, oldest: id, newest: id}
			continue
		}
		t.lines++
		t.first, t.last = min(t.first, ts), max(t.last, ts)
		t.oldest, t.newest = min(t.oldest, id), max(t.newest, id)
	}
}

func (lt lineTotals) save(tx *sql.Tx) error {
	if len(lt) == 0 {
		return nil
	}
	ins, err := tx.Prepare(`INSERT INTO totals (stream, minute, pattern, level, lines, first, last, oldest, newest) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (stream, minute, pattern, level) DO UPDATE SET lines = lines + excluded.lines,
			first = min(first, excluded.first), last = max(last, excluded.last),
			oldest = min(oldest, excluded.oldest), newest = max(newest, excluded.newest)`)
	if err != nil {
		return err
	}
	defer ins.Close()
	for k, t := range lt {
		if _, err := ins.Exec(k.stream, k.minute, k.pattern, k.level, t.lines, t.first, t.last, t.oldest, t.newest); err != nil {
			return err
		}
	}
	return nil
}

// loadCounted works out how far the day's totals reach. Callers hold
// Store.writeMu, or are opening the day.
func (d *day) loadCounted() error {
	var newest, counted sql.NullInt64
	if err := d.db.QueryRow(`SELECT max(id) FROM lines`).Scan(&newest); err != nil {
		return err
	}
	if err := d.db.QueryRow(`SELECT max(newest) FROM totals WHERE stream = ?`, allStreams).Scan(&counted); err != nil {
		return err
	}
	d.countedTo = counted.Int64
	d.counted.Store(!d.ungrouped && d.countedTo >= newest.Int64)
	return nil
}

// countOldLines adds lines stored before totals existed to them, newest day
// first, a batch at a time so writers aren't held up for long. It rests as
// long as it works, to leave the CPU for everything else.
func (s *Store) countOldLines() {
	for {
		start := time.Now()
		more, err := s.countBatch(10_000)
		if err != nil || !more {
			return
		}
		select {
		case <-s.stop:
			return
		case <-time.After(time.Since(start)):
		}
	}
}

func (s *Store) countBatch(n int) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.daysIn(0, 1<<62) {
		// Grouping changes a line's pattern, so it has to finish first.
		if d.counted.Load() || d.ungrouped {
			continue
		}
		rows, err := d.db.Query(`SELECT id, ts, stream, level, pattern FROM lines WHERE id > ? ORDER BY id LIMIT ?`, d.countedTo, n)
		if err != nil {
			return false, err
		}
		totals := lineTotals{}
		last := d.countedTo
		for rows.Next() {
			var id, ts, stream int64
			var level int
			var pattern uint32
			if err := rows.Scan(&id, &ts, &stream, &level, &pattern); err != nil {
				rows.Close()
				return false, err
			}
			totals.add(stream, ts, level, pattern, id)
			last = id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		if len(totals) == 0 {
			d.counted.Store(true) // caught up, and nothing can be added meanwhile
			continue
		}
		tx, err := d.db.Begin()
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
		if err := totals.save(tx); err != nil {
			return false, err
		}
		if err := tx.Commit(); err != nil {
			return false, err
		}
		d.countedTo = last
		return true, nil
	}
	return false, nil
}

// dropTotals takes streams out of the totals, as part of deleting their
// lines. What's left of the all-streams rows is added up again, since a
// minute's first and last times can't be subtracted from.
func dropTotals(tx *sql.Tx, streams string) error {
	for _, q := range []string{
		`DELETE FROM totals WHERE stream IN (0,` + streams + `)`,
		`INSERT INTO totals SELECT 0, minute, pattern, level, sum(lines), min(first), max(last), min(oldest), max(newest)
			FROM totals GROUP BY minute, pattern, level`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

// totalsWhere is where for the totals table, without the times. ok is false
// when the totals can't answer: they aren't complete, or the query looks
// inside lines.
func (d *day) totalsWhere(c compiled) (clause string, ok bool) {
	if !d.counted.Load() || c.fts != (ftsParts{}) {
		return "", false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	for _, f := range c.fields {
		if len(d.fieldKeys(f.key)) > 0 {
			return "", false
		}
	}
	// Fields that no line has can still be tags, which streams carry.
	var ids []int64
	for _, st := range d.streams {
		if c.sf.match(st) && !hasMismatch(c.fields, st) {
			ids = append(ids, st.ID)
		}
	}
	if len(ids) == len(d.streams) {
		ids = []int64{allStreams}
	}
	return strings.Join(append([]string{"stream IN (" + joinNums(ids) + ")"}, c.lineConds()...), " AND "), true
}

// idRange gives line IDs that every line in [from, to) falls between. ok is
// false when the totals can't narrow them down.
func (d *day) idRange(from, to int64) (lo, hi int64, ok bool) {
	if !d.counted.Load() || from <= d.num*dayMs && to >= (d.num+1)*dayMs {
		return 0, 0, false
	}
	var a, b sql.NullInt64
	err := d.db.QueryRow(`SELECT min(oldest), max(newest) FROM totals WHERE stream = ? AND minute BETWEEN ? AND ?`,
		allStreams, from/minuteMs, (to-1)/minuteMs).Scan(&a, &b)
	return a.Int64, b.Int64, err == nil
}

// hasMismatch reports whether a stream's tags fail any of the filters.
func hasMismatch(fields []fieldFilter, st *Stream) bool {
	for _, f := range fields {
		v, has := st.Tags[f.key]
		if (has && f.matchValue(v)) == f.negate {
			return true
		}
	}
	return false
}

// part is a stretch of one day that a query reads from a single table:
// totals for whole minutes, or else lines.
type part struct {
	d      *day
	totals bool
	clause string
	args   []any
}

// parts splits a query by day, newest first, and by where its counts can
// come from. Callers hold s.mu. With useTotals false it's all lines.
func (s *Store) parts(q Query, c compiled, useTotals bool) []part {
	var out []part
	for _, d := range s.daysIn(q.From, q.To) {
		clause, args, ok := d.where(q, c)
		if !ok {
			continue
		}
		totals, ok := "", false
		if useTotals {
			totals, ok = d.totalsWhere(c)
		}
		from, to := max(q.From, d.num*dayMs), min(q.To, (d.num+1)*dayMs)
		a, b := (from+minuteMs-1)/minuteMs, to/minuteMs // whole minutes
		if !ok || a >= b {
			out = append(out, part{d, false, clause, args})
			continue
		}
		lines := func(from, to int64) {
			if from < to {
				// where puts the times first.
				out = append(out, part{d, false, clause, append([]any{from, to}, args[2:]...)})
			}
		}
		lines(b*minuteMs, to)
		out = append(out, part{d, true, totals + " AND minute >= ? AND minute < ?", []any{a, b}})
		lines(from, a*minuteMs)
	}
	return out
}
