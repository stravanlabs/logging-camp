// Package tracestore keeps spans in one SQLite file per UTC day, like
// logstore. A span lives in the file for the day it started, and
// retention deletes whole files.
//
// Spans where a request enters a service (a root span, or a server or
// consumer span) are marked as entries. They are what the services table
// counts: requests, errors and how long they took.
package tracestore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"github.com/stravanlabs/logging-camp/internal/model"
	_ "modernc.org/sqlite"
)

const dayMs = 86_400_000

const schema = `
CREATE TABLE IF NOT EXISTS spans (
	id        INTEGER PRIMARY KEY,
	trace_id  TEXT NOT NULL,
	span_id   TEXT NOT NULL,
	parent_id TEXT NOT NULL,
	service   TEXT NOT NULL,
	host      TEXT NOT NULL,
	name      TEXT NOT NULL,
	kind      TEXT NOT NULL,
	start     INTEGER NOT NULL, -- unix microseconds
	duration  INTEGER NOT NULL, -- microseconds
	bucket    INTEGER NOT NULL, -- durBucket(duration), for percentiles
	error     INTEGER NOT NULL,
	status    TEXT NOT NULL,
	entry     INTEGER NOT NULL,
	attrs     TEXT NOT NULL,
	events    TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS spans_id ON spans (trace_id, span_id);
CREATE INDEX IF NOT EXISTS spans_entry ON spans (entry, start);
CREATE INDEX IF NOT EXISTS spans_service ON spans (service, entry, start);
`

const spanCols = `trace_id, span_id, parent_id, service, host, name, kind, start, duration, error, status, attrs, events`

var ErrInvalid = errors.New("invalid span")

// Limits on what one span may carry.
const (
	maxAttrs     = 128
	maxValue     = 2000
	maxName      = 300
	maxEvents    = 64
	maxTraceRows = 10_000
)

type Store struct {
	dir       string
	retention time.Duration
	// Redactor masks secrets in attributes and status messages as spans
	// arrive; nil masks nothing. Set it before the first Ingest.
	Redactor *logparse.Redactor

	writeMu sync.Mutex
	mu      sync.RWMutex // guards days
	days    map[int64]*sql.DB
}

var dayFile = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\.db$`)

// Open opens every day file in dir, creating dir if needed.
func Open(dir string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("tracestore: %w", err)
	}
	s := &Store{dir: dir, retention: retention, days: map[int64]*sql.DB{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("tracestore: %w", err)
	}
	for _, e := range entries {
		m := dayFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		t, err := time.Parse("2006-01-02", m[1])
		if err != nil {
			continue
		}
		num := t.UnixMilli() / dayMs
		db, err := s.openDay(num)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.days[num] = db
	}
	return s, nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for num, db := range s.days {
		db.Close()
		delete(s.days, num)
	}
	return nil
}

func (s *Store) path(num int64) string {
	return filepath.Join(s.dir, time.UnixMilli(num*dayMs).UTC().Format("2006-01-02")+".db")
}

func (s *Store) openDay(num int64) (*sql.DB, error) {
	file := s.path(num)
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("tracestore: %s: %w", filepath.Base(file), err)
	}
	return db, nil
}

func (s *Store) getDay(num int64) (*sql.DB, error) {
	s.mu.RLock()
	db := s.days[num]
	s.mu.RUnlock()
	if db != nil {
		return db, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if db := s.days[num]; db != nil {
		return db, nil
	}
	db, err := s.openDay(num)
	if err != nil {
		return nil, err
	}
	s.days[num] = db
	return db, nil
}

// daysIn lists open days that overlap [from, to) in unix ms, newest first.
// The caller holds mu.
func (s *Store) daysIn(from, to int64) []*sql.DB {
	var nums []int64
	for num := range s.days {
		if num >= from/dayMs && num <= (to-1)/dayMs {
			nums = append(nums, num)
		}
	}
	slices.Sort(nums)
	slices.Reverse(nums)
	out := make([]*sql.DB, len(nums))
	for i, n := range nums {
		out[i] = s.days[n]
	}
	return out
}

var (
	traceID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanID  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// ValidTraceID reports whether id looks like a trace ID: 32 hex digits.
func ValidTraceID(id string) bool { return traceID.MatchString(id) }

// Ingest stores spans, skipping ones that are malformed, older than the
// retention or from the future. A span sent twice is kept once. It
// returns how many were stored.
func (s *Store) Ingest(spans []model.Span, now time.Time) (int, error) {
	nowUs := now.UnixMicro()
	oldest := nowUs - s.retention.Microseconds()
	byDay := map[int64][]model.Span{}
	for _, sp := range spans {
		if !traceID.MatchString(sp.TraceID) || !spanID.MatchString(sp.SpanID) || (sp.ParentID != "" && !spanID.MatchString(sp.ParentID)) ||
			sp.Start < oldest || sp.Start > nowUs+5*60e6 || sp.Duration < 0 {
			continue
		}
		s.clean(&sp)
		byDay[sp.Start/1000/dayMs] = append(byDay[sp.Start/1000/dayMs], sp)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	stored := 0
	for num, batch := range byDay {
		db, err := s.getDay(num)
		if err != nil {
			return stored, err
		}
		n, err := insert(db, batch)
		stored += n
		if err != nil {
			return stored, err
		}
	}
	return stored, nil
}

func (s *Store) clean(sp *model.Span) {
	sp.Name = clip(s.Redactor.Text(sp.Name), maxName)
	if sp.Name == "" {
		sp.Name = "(unnamed)"
	}
	sp.Service = clip(sp.Service, maxName)
	if sp.Service == "" {
		sp.Service = "unknown_service"
	}
	sp.Host = clip(sp.Host, maxName)
	sp.Status = clip(s.Redactor.Text(sp.Status), maxValue)
	sp.Attrs = s.cleanAttrs(sp.Attrs)
	if len(sp.Events) > maxEvents {
		sp.Events = sp.Events[:maxEvents]
	}
	for i := range sp.Events {
		sp.Events[i].Name = clip(s.Redactor.Text(sp.Events[i].Name), maxName)
		sp.Events[i].Attrs = s.cleanAttrs(sp.Events[i].Attrs)
	}
}

func (s *Store) cleanAttrs(attrs map[string]string) map[string]string {
	if len(attrs) > maxAttrs {
		keys := make([]string, 0, len(attrs))
		for k := range attrs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys[maxAttrs:] {
			delete(attrs, k)
		}
	}
	s.Redactor.Apply("", attrs)
	for k, v := range attrs {
		attrs[k] = clip(v, maxValue)
	}
	return attrs
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

func insert(db *sql.DB, spans []model.Span) (int, error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO spans (` + spanCols + `, bucket, entry) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()
	n := 0
	for _, sp := range spans {
		attrs, events := "{}", "" // attrs is always JSON, for json_extract
		if len(sp.Attrs) > 0 {
			b, _ := json.Marshal(sp.Attrs)
			attrs = string(b)
		}
		if len(sp.Events) > 0 {
			b, _ := json.Marshal(sp.Events)
			events = string(b)
		}
		entry := sp.ParentID == "" || sp.Kind == "server" || sp.Kind == "consumer"
		res, err := stmt.Exec(sp.TraceID, sp.SpanID, sp.ParentID, sp.Service, sp.Host, sp.Name, sp.Kind, sp.Start, sp.Duration,
			sp.Error, sp.Status, attrs, events, durBucket(sp.Duration), entry)
		if err != nil {
			return 0, err
		}
		if k, _ := res.RowsAffected(); k > 0 {
			n++
		}
	}
	return n, tx.Commit()
}

// Durations are kept in buckets 5% wide, so percentiles come from a
// GROUP BY instead of sorting every span. They're off by 2.5% at most.
const bucketBase = 1.05

func durBucket(us int64) int {
	return int(math.Floor(math.Log(float64(max(us, 1))) / math.Log(bucketBase)))
}

func bucketValue(b int) int64 {
	return int64(math.Round(math.Pow(bucketBase, float64(b)+0.5)))
}

func scanSpan(rows *sql.Rows) (model.Span, error) {
	var sp model.Span
	var attrs, events string
	err := rows.Scan(&sp.TraceID, &sp.SpanID, &sp.ParentID, &sp.Service, &sp.Host, &sp.Name, &sp.Kind, &sp.Start, &sp.Duration,
		&sp.Error, &sp.Status, &attrs, &events)
	if attrs != "" {
		json.Unmarshal([]byte(attrs), &sp.Attrs)
	}
	if events != "" {
		json.Unmarshal([]byte(events), &sp.Events)
	}
	return sp, err
}

// Trace returns a trace's spans, oldest first.
func (s *Store) Trace(id string) ([]model.Span, error) {
	if !traceID.MatchString(id) {
		return nil, fmt.Errorf("%w: %q isn't a trace ID", ErrInvalid, id)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []model.Span
	for _, db := range s.daysIn(0, 1<<62) {
		rows, err := db.Query(`SELECT `+spanCols+` FROM spans WHERE trace_id = ? LIMIT ?`, id, maxTraceRows-len(out))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			sp, err := scanSpan(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, sp)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if len(out) >= maxTraceRows {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}

func (s *Store) fileSize(num int64) int64 {
	var n int64
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if fi, err := os.Stat(s.path(num) + suffix); err == nil {
			n += fi.Size()
		}
	}
	return n
}

// Prune deletes day files entirely older than the retention, then the
// oldest days until the total fits maxBytes (0 means no limit). Today's
// file is never deleted. It returns the files removed.
func (s *Store) Prune(now time.Time, maxBytes int64) ([]string, error) {
	// Deleting a file waits for running queries, and makes every save and new
	// query wait too. So first check, without waiting, that there's a reason to.
	s.mu.RLock()
	due := s.due(now, maxBytes)
	s.mu.RUnlock()
	if len(due) == 0 {
		return nil, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	var removed []string
	for _, num := range s.due(now, maxBytes) { // again, as it may have changed
		s.days[num].Close()
		delete(s.days, num)
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Remove(s.path(num) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return removed, err
			}
		}
		removed = append(removed, filepath.Base(s.path(num)))
	}
	return removed, nil
}

// due lists the days Prune should delete, oldest first. Callers hold s.mu.
func (s *Store) due(now time.Time, maxBytes int64) []int64 {
	today := now.UnixMilli() / dayMs
	cutoff := (now.UnixMilli() - s.retention.Milliseconds()) / dayMs
	nums := make([]int64, 0, len(s.days))
	var total int64
	sizes := map[int64]int64{}
	for num := range s.days {
		nums = append(nums, num)
		sizes[num] = s.fileSize(num)
		total += sizes[num]
	}
	slices.Sort(nums)
	for i, num := range nums {
		if num >= today || (num >= cutoff && (maxBytes <= 0 || total <= maxBytes)) {
			return nums[:i]
		}
		total -= sizes[num]
	}
	return nums
}

// likeEscape makes s match literally inside a LIKE pattern.
func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
