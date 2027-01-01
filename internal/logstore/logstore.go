// Package logstore keeps log lines in one SQLite file per UTC day, each
// with a full-text index. Retention deletes whole files, so disk space
// comes back at once and no huge DELETE ever runs.
//
// A stream is one (host, source, tags) combination, like a series for
// metrics. Lines point at their stream, which keeps rows small and makes
// host and source filters cheap.
package logstore

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"github.com/stravanlabs/logging-camp/internal/model"
	_ "modernc.org/sqlite"
)

const (
	dayMs = 86_400_000
	// IDs are global: day number * idSpan + the row's id in that day's file.
	// That keeps them unique, roughly ordered by arrival, and small enough
	// for JavaScript numbers.
	idSpan = 10_000_000_000
)

const schema = `
CREATE TABLE IF NOT EXISTS streams (
	id     INTEGER PRIMARY KEY,
	host   TEXT NOT NULL,
	source TEXT NOT NULL,
	tags   TEXT NOT NULL DEFAULT '',
	UNIQUE (host, source, tags)
);
CREATE TABLE IF NOT EXISTS lines (
	id      INTEGER PRIMARY KEY,
	ts      INTEGER NOT NULL,
	stream  INTEGER NOT NULL,
	level   INTEGER NOT NULL,
	message TEXT NOT NULL,
	attrs   TEXT NOT NULL DEFAULT '',
	pattern INTEGER NOT NULL DEFAULT 0 -- logparse.PatternID; 0 until grouped
);
CREATE INDEX IF NOT EXISTS lines_ts ON lines (ts);
CREATE INDEX IF NOT EXISTS lines_stream_ts ON lines (stream, ts);
CREATE VIRTUAL TABLE IF NOT EXISTS lines_fts USING fts5 (message, attrs, content='', contentless_delete=1);
CREATE TABLE IF NOT EXISTS fields (
	key   TEXT PRIMARY KEY,
	lines INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS patterns (
	id       INTEGER PRIMARY KEY,
	template TEXT NOT NULL,
	lines    INTEGER NOT NULL,
	first    INTEGER NOT NULL,
	last     INTEGER NOT NULL
);
`

// migrate brings a day file written by an older version up to date. Its
// lines get patterns later, in the background.
const migrate = `ALTER TABLE lines ADD COLUMN pattern INTEGER NOT NULL DEFAULT 0`

const patternIndex = `CREATE INDEX IF NOT EXISTS lines_pattern ON lines (pattern, ts)`

// lineCols are the columns query reads.
const lineCols = `id, ts, stream, level, message, attrs, pattern`

// Levels are stored as small integers; Levels[i] names level i.
var Levels = []string{"other", logparse.Debug, logparse.Info, logparse.Warn, logparse.Error}

func levelNum(lv string) int {
	if i := slices.Index(Levels, lv); i > 0 {
		return i
	}
	return 0
}

// levelName is what the API shows; unknown levels are "".
func levelName(n int) string {
	if n <= 0 || n >= len(Levels) {
		return ""
	}
	return Levels[n]
}

var ErrInvalid = errors.New("invalid log payload")

type Store struct {
	dir       string
	retention time.Duration
	// Redactor masks secrets in lines as they arrive; nil masks nothing.
	// Set it before the first Ingest.
	Redactor *logparse.Redactor

	writeMu sync.Mutex   // one writer at a time; prune takes it too
	mu      sync.RWMutex // guards days; prune holds it exclusively
	days    map[int64]*day
	head    atomic.Int64 // highest id handed out

	stop chan struct{} // closed by Close, to end catchUp
	wg   sync.WaitGroup
}

type day struct {
	num int64
	db  *sql.DB

	mu      sync.RWMutex
	streams map[string]*Stream
	byID    map[int64]*Stream
	fields  map[string]int // attribute names, and how many lines have each

	ungrouped bool        // some lines have no pattern yet; guarded by Store.writeMu
	counted   atomic.Bool // the totals cover every line; set under Store.writeMu
	countedTo int64       // until then, the last line ID they cover; guarded by Store.writeMu
}

type Stream struct {
	ID     int64
	Host   string
	Source string
	Tags   map[string]string
	key    string
}

// Line is one stored entry, as the API returns it.
type Line struct {
	ID      int64             `json:"id"`
	Ts      int64             `json:"ts"` // unix milliseconds
	Host    string            `json:"host"`
	Source  string            `json:"source"`
	Level   string            `json:"level"`
	Message string            `json:"message"`
	Tags    map[string]string `json:"tags,omitempty"`
	Attrs   map[string]string `json:"attrs,omitempty"`
	Pattern string            `json:"pattern,omitempty"` // the group of similar lines it's in
}

var dayFile = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})\.db$`)

// Open opens every day file in dir, creating dir if needed. Lines older
// than retention are refused at ingest; Prune deletes old files.
func Open(dir string, retention time.Duration) (*Store, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("logstore: %w", err)
	}
	s := &Store{dir: dir, retention: retention, days: map[int64]*day{}, stop: make(chan struct{})}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("logstore: %w", err)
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
		d, err := s.openDay(t.UnixMilli() / dayMs)
		if err != nil {
			s.Close()
			return nil, err
		}
		s.days[d.num] = d
	}
	// Resume ids after the newest line on disk.
	var newest int64 = -1
	for num := range s.days {
		newest = max(newest, num)
	}
	if newest >= 0 {
		var maxID sql.NullInt64
		s.days[newest].db.QueryRow(`SELECT max(id) FROM lines`).Scan(&maxID)
		s.head.Store(newest*idSpan + maxID.Int64)
	}
	for _, d := range s.days {
		if d.ungrouped || !d.counted.Load() {
			s.wg.Add(1)
			go s.catchUp()
			break
		}
	}
	return s, nil
}

// catchUp brings files written by older versions up to date, in the
// background.
func (s *Store) catchUp() {
	defer s.wg.Done()
	s.groupOldLines()
	s.countOldLines()
}

func (s *Store) Close() error {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for num, d := range s.days {
		d.db.Close()
		delete(s.days, num)
	}
	return nil
}

func (s *Store) path(num int64) string {
	return filepath.Join(s.dir, time.UnixMilli(num*dayMs).UTC().Format("2006-01-02")+".db")
}

func (s *Store) openDay(num int64) (*day, error) {
	file := s.path(num)
	db, err := sql.Open("sqlite", "file:"+file+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema + totalsSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("logstore: %s: %w", filepath.Base(file), err)
	}
	var hasPattern bool
	db.QueryRow(`SELECT count(*) > 0 FROM pragma_table_info('lines') WHERE name = 'pattern'`).Scan(&hasPattern)
	if !hasPattern {
		if _, err := db.Exec(migrate); err != nil {
			db.Close()
			return nil, fmt.Errorf("logstore: %s: %w", filepath.Base(file), err)
		}
	}
	if _, err := db.Exec(patternIndex); err != nil {
		db.Close()
		return nil, fmt.Errorf("logstore: %s: %w", filepath.Base(file), err)
	}
	d := &day{num: num, db: db, streams: map[string]*Stream{}, byID: map[int64]*Stream{}, fields: map[string]int{}}
	db.QueryRow(`SELECT EXISTS (SELECT 1 FROM lines WHERE pattern = 0)`).Scan(&d.ungrouped)
	if err := d.loadCounted(); err != nil {
		db.Close()
		return nil, fmt.Errorf("logstore: %s: %w", filepath.Base(file), err)
	}
	frows, err := db.Query(`SELECT key, lines FROM fields`)
	if err != nil {
		db.Close()
		return nil, err
	}
	for frows.Next() {
		var k string
		var n int
		if err := frows.Scan(&k, &n); err != nil {
			frows.Close()
			db.Close()
			return nil, err
		}
		d.fields[k] = n
	}
	frows.Close()
	rows, err := db.Query(`SELECT id, host, source, tags FROM streams`)
	if err != nil {
		db.Close()
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st := &Stream{}
		var tags string
		if err := rows.Scan(&st.ID, &st.Host, &st.Source, &tags); err != nil {
			db.Close()
			return nil, err
		}
		st.Tags = model.ParseTags(tags)
		st.key = streamKey(st.Host, st.Source, tags)
		d.streams[st.key] = st
		d.byID[st.ID] = st
	}
	return d, rows.Err()
}

// getDay returns an open day, creating its file when create is set.
func (s *Store) getDay(num int64, create bool) (*day, error) {
	s.mu.RLock()
	d := s.days[num]
	s.mu.RUnlock()
	if d != nil || !create {
		return d, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.days[num]; d != nil {
		return d, nil
	}
	d, err := s.openDay(num)
	if err != nil {
		return nil, err
	}
	s.days[num] = d
	return d, nil
}

func streamKey(host, source, tags string) string { return host + "\x00" + source + "\x00" + tags }

func (d *day) stream(key string) *Stream {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.streams[key]
}

// Head is the newest id, for following new lines as they arrive.
func (s *Store) Head() int64 { return s.head.Load() }

type pendingLine struct {
	ts     int64
	key    string
	source string
	tags   map[string]string
	tagStr string
	level  int
	msg    string
	attrs  string
	keys   []string // attribute names, for the fields table

	pattern  uint32
	template string
}

// Ingest stores a payload and returns how many lines it kept. Each line is
// parsed (JSON, logfmt and other structured lines become fields) and its
// secrets masked. Lines with bad tags, nothing in them, or a timestamp
// older than the retention window are skipped; timestamps from the future
// are clamped to now.
func (s *Store) Ingest(p model.LogPayload, now time.Time) (int, error) {
	if !model.ValidName(p.Host) {
		return 0, fmt.Errorf("%w: host %q", ErrInvalid, p.Host)
	}
	base, ok := model.CleanTags(p.Tags)
	if !ok {
		return 0, fmt.Errorf("%w: bad payload tags", ErrInvalid)
	}
	nowMs := now.UnixMilli()
	oldest := nowMs - s.retention.Milliseconds()
	byDay := map[int64][]pendingLine{}
	for _, l := range p.Lines {
		en := logparse.Analyze(logparse.Sanitize(l.Message), now)
		attrs := en.Attrs
		if len(l.Attrs) > 0 {
			if attrs == nil {
				attrs = make(map[string]string, len(l.Attrs))
			}
			for k, v := range l.Attrs {
				attrs[k] = v // the sender's own fields win
			}
		}
		msg := logparse.LiftStack(en.Message, attrs)
		msg = logparse.Truncate(s.Redactor.Apply(msg, attrs))
		attrs = logparse.CapAttrs(attrs)
		if msg == "" && len(attrs) == 0 {
			continue
		}
		ts := logparse.Millis(l.Ts)
		if ts == 0 && !en.Time.IsZero() {
			ts = en.Time.Time.UnixMilli() // a zoneless time is taken as UTC
		}
		if ts == 0 || ts > nowMs+5*60_000 {
			ts = nowMs
		}
		if ts < oldest {
			continue
		}
		tags := base
		if len(l.Tags) > 0 {
			tags = make(map[string]string, len(base)+len(l.Tags))
			for k, v := range base {
				tags[k] = v
			}
			for k, v := range l.Tags {
				tags[k] = v
			}
		}
		tags, ok := model.CleanTags(tags)
		if !ok {
			continue
		}
		source := cleanSource(l.Source)
		lv := logparse.NormalizeLevel(l.Level)
		if lv == "" {
			lv = en.Level
		}
		tagStr := model.FormatTags(tags)
		tpl := logparse.Pattern(msg, attrs)
		byDay[ts/dayMs] = append(byDay[ts/dayMs], pendingLine{
			ts: ts, key: streamKey(p.Host, source, tagStr), source: source, tags: tags, tagStr: tagStr,
			level: levelNum(lv), msg: msg, attrs: encodeAttrs(attrs), keys: sortedKeysOf(attrs),
			pattern: logparse.PatternID(tpl), template: tpl,
		})
	}
	if len(byDay) == 0 {
		return 0, nil
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	nums := make([]int64, 0, len(byDay))
	for num := range byDay {
		nums = append(nums, num)
	}
	slices.Sort(nums)
	accepted := 0
	for _, num := range nums {
		d, err := s.getDay(num, true)
		if err != nil {
			return accepted, err
		}
		maxID, stored, err := d.insert(p.Host, byDay[num])
		if err != nil {
			return accepted, err
		}
		accepted += stored
		if gid := num*idSpan + maxID; gid > s.head.Load() {
			s.head.Store(gid)
		}
	}
	return accepted, nil
}

// Each day's streams and field names live in memory, so without limits a
// sender could make a new one for every line, with random sources, tags or
// field names. Past maxStreamsPerDay, lines that would start a new stream
// are rejected. Past maxFieldNamesPerDay, lines are still stored, but new
// field names stop being offered as search suggestions.
var (
	maxStreamsPerDay    = 100_000
	maxFieldNamesPerDay = 10_000
)

// knowsFieldName says whether the day already lists field name k.
func (d *day) knowsFieldName(k string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.fields[k]
	return ok
}

// insert stores lines and returns the newest id and how many it stored.
func (d *day) insert(host string, lines []pendingLine) (int64, int, error) {
	d.mu.RLock()
	streams, fieldNames := len(d.streams), len(d.fields)
	d.mu.RUnlock()
	newFields := 0
	stored := 0

	tx, err := d.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()
	insStream, err := tx.Prepare(`INSERT INTO streams (host, source, tags) VALUES (?, ?, ?)
		ON CONFLICT (host, source, tags) DO UPDATE SET host = excluded.host RETURNING id`)
	if err != nil {
		return 0, 0, err
	}
	defer insStream.Close()
	insLine, err := tx.Prepare(`INSERT INTO lines (ts, stream, level, message, attrs, pattern) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return 0, 0, err
	}
	defer insLine.Close()
	insFTS, err := tx.Prepare(`INSERT INTO lines_fts (rowid, message, attrs) VALUES (?, ?, ?)`)
	if err != nil {
		return 0, 0, err
	}
	defer insFTS.Close()
	fieldCounts := map[string]int{}
	groups := patternCounts{}
	totals := lineTotals{}

	created := map[string]*Stream{}
	var maxID int64
	for _, l := range lines {
		st := d.stream(l.key)
		if st == nil {
			st = created[l.key]
		}
		if st == nil {
			if streams+len(created) >= maxStreamsPerDay {
				continue
			}
			st = &Stream{Host: host, Source: l.source, Tags: l.tags, key: l.key}
			if err := insStream.QueryRow(host, l.source, l.tagStr).Scan(&st.ID); err != nil {
				return 0, 0, err
			}
			created[l.key] = st
		}
		res, err := insLine.Exec(l.ts, st.ID, l.level, l.msg, l.attrs, l.pattern)
		if err != nil {
			return 0, 0, err
		}
		id, _ := res.LastInsertId()
		if _, err := insFTS.Exec(id, l.msg, l.attrs); err != nil {
			return 0, 0, err
		}
		for _, k := range l.keys {
			if _, ok := fieldCounts[k]; !ok && !d.knowsFieldName(k) {
				if fieldNames+newFields >= maxFieldNamesPerDay {
					continue
				}
				newFields++
			}
			fieldCounts[k]++
		}
		stored++
		groups.add(l.pattern, l.template, l.ts)
		totals.add(st.ID, l.ts, l.level, l.pattern, id)
		maxID = max(maxID, id)
	}
	if err := groups.save(tx); err != nil {
		return 0, 0, err
	}
	if d.counted.Load() { // otherwise countOldLines will get to these
		if err := totals.save(tx); err != nil {
			return 0, 0, err
		}
	}
	for k, n := range fieldCounts {
		if _, err := tx.Exec(`INSERT INTO fields (key, lines) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET lines = lines + excluded.lines`, k, n); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	d.mu.Lock()
	for k, st := range created {
		d.streams[k] = st
		d.byID[st.ID] = st
	}
	for k, n := range fieldCounts {
		d.fields[k] += n
	}
	d.mu.Unlock()
	return maxID, stored, nil
}

func cleanSource(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(logparse.Clean(s), "\n", " "))
	if len(s) > 200 {
		s = s[:200]
	}
	if s == "" {
		return "app"
	}
	return s
}

// encodeAttrs stores per-line fields as JSON. HTML escaping is off, so the
// full-text index sees the same words as the search box.
func encodeAttrs(attrs map[string]string) string {
	if len(attrs) == 0 {
		return ""
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(attrs)
	return strings.TrimSuffix(b.String(), "\n")
}

func sortedKeysOf(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// Query selects lines. Host and Source are globs in which * matches
// anything, slashes included, since sources are often file paths; empty
// matches all. Every entry in Tags must match exactly, and "*" only
// requires the key.
type Query struct {
	From, To int64 // unix milliseconds; From inclusive, To exclusive
	Host     string
	Source   string
	Tags     map[string]string
	Levels   []string // names from Levels; "other" is lines with no level
	Text     string   // search words; see ftsQuery
	Limit    int

	// Before pages backwards: lines strictly older than (ts, id).
	BeforeTs, BeforeID int64
	// After and UpTo follow new arrivals: ids in (After, UpTo].
	After, UpTo int64
}

// streamFilter is a Query's stream conditions, compiled once per query.
// Every host and source matcher must agree.
type streamFilter struct {
	hosts, sources []matcher
	tags           map[string]string
}

// matcher is a glob that must match, or with negate must not. A nil re
// matches everything.
type matcher struct {
	re     *regexp.Regexp
	negate bool
}

func (m matcher) ok(s string) bool { return (m.re == nil || m.re.MatchString(s)) != m.negate }

func (q Query) streams() streamFilter {
	sf := streamFilter{tags: q.Tags}
	if re := glob(q.Host); re != nil {
		sf.hosts = append(sf.hosts, matcher{re: re})
	}
	if re := glob(q.Source); re != nil {
		sf.sources = append(sf.sources, matcher{re: re})
	}
	return sf
}

func (f streamFilter) any() bool { return len(f.hosts) > 0 || len(f.sources) > 0 || len(f.tags) > 0 }

// maxGlob is the longest host, source or value pattern a search may use.
// Much longer ones would make huge regular expressions.
const maxGlob = 200

// matchNothing stands in for a pattern that can't be compiled: "a" followed
// by the start of the text never matches.
var matchNothing = regexp.MustCompile(`a^`)

// glob compiles a pattern; nil means "match everything". It never panics: a
// pattern that won't compile matches nothing. compile refuses long patterns
// first, so users see an error rather than an empty result.
func glob(p string) *regexp.Regexp {
	if p == "" || p == "*" {
		return nil
	}
	if len(p) > maxGlob {
		return matchNothing
	}
	var b strings.Builder
	b.WriteString("^")
	for _, r := range p {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return matchNothing
	}
	return re
}

// globAny matches any of several globs; nil when one of them is "*".
func globAny(globs []string) *regexp.Regexp {
	var alts []string
	for _, g := range globs {
		re := glob(g)
		if re == nil {
			return nil
		}
		alts = append(alts, re.String())
	}
	if len(alts) == 0 {
		return nil
	}
	re, err := regexp.Compile(strings.Join(alts, "|"))
	if err != nil {
		return matchNothing
	}
	return re
}

func (f streamFilter) match(st *Stream) bool {
	for _, m := range f.hosts {
		if !m.ok(st.Host) {
			return false
		}
	}
	for _, m := range f.sources {
		if !m.ok(st.Source) {
			return false
		}
	}
	for k, want := range f.tags {
		got, ok := st.Tags[k]
		if !ok || (want != "*" && got != want) {
			return false
		}
	}
	return true
}

// where builds the shared WHERE clause for one day. ok is false when no
// stream in that day can match, so the day can be skipped.
func (d *day) where(q Query, c compiled) (clause string, args []any, ok bool) {
	conds := []string{"ts >= ?", "ts < ?"}
	args = []any{q.From, q.To}
	sf, fts := c.sf, c.fts
	if sf.any() {
		d.mu.RLock()
		var ids []string
		for _, st := range d.streams {
			if sf.match(st) {
				ids = append(ids, fmt.Sprint(st.ID))
			}
		}
		d.mu.RUnlock()
		if len(ids) == 0 {
			return "", nil, false
		}
		conds = append(conds, "stream IN ("+strings.Join(ids, ",")+")")
	}
	if c.levels != nil && len(c.levels) == 0 {
		return "", nil, false
	}
	conds = append(conds, c.lineConds()...)
	match := []string{}
	if fts.match != "" {
		match = append(match, fts.match)
	}
	for _, f := range c.fields {
		cond, fargs, pre, ok := d.fieldSQL(f)
		if !ok {
			return "", nil, false
		}
		if cond != "" {
			conds = append(conds, cond)
			args = append(args, fargs...)
		}
		if pre != "" {
			match = append(match, pre)
		}
	}
	if len(match) == 0 && fts.exclude == "" {
		return strings.Join(conds, " AND "), args, true
	}
	// The full-text index knows nothing of time. Without a range of IDs it
	// would list a word's every match that day, even to search a minute.
	words := "SELECT rowid FROM lines_fts WHERE lines_fts MATCH ?"
	if lo, hi, ok := d.idRange(q.From, q.To); ok {
		words += fmt.Sprintf(" AND rowid BETWEEN %d AND %d", lo, hi)
	}
	if len(match) > 0 {
		conds = append(conds, "id IN ("+words+")")
		args = append(args, strings.Join(match, " AND "))
	}
	if fts.exclude != "" {
		conds = append(conds, "id NOT IN ("+words+")")
		args = append(args, fts.exclude)
	}
	return strings.Join(conds, " AND "), args, true
}

// lineConds are the conditions on level and pattern.
func (c compiled) lineConds() []string {
	var conds []string
	if c.levels != nil {
		conds = append(conds, "level IN ("+joinNums(c.levels)+")")
	}
	if len(c.patterns) > 0 {
		conds = append(conds, "pattern IN ("+joinNums(c.patterns)+")")
	}
	if len(c.notPatterns) > 0 {
		conds = append(conds, "pattern NOT IN ("+joinNums(c.notPatterns)+")")
	}
	return conds
}

// days lists open day numbers that overlap [from, to), newest first.
func (s *Store) daysIn(from, to int64) []*day {
	var out []*day
	for num, d := range s.days {
		if num >= from/dayMs && num <= (to-1)/dayMs {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].num > out[j].num })
	return out
}

// Search returns matching lines, newest first. With After set it returns
// the newest lines that arrived after that id instead.
func (s *Store) Search(q Query) ([]Line, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 100
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q)
	if err != nil {
		return nil, err
	}
	out := []Line{}
	tailing := q.After > 0 || q.UpTo > 0
	for _, d := range s.daysIn(q.From, q.To) {
		if tailing && (d.num < q.After/idSpan || (q.UpTo > 0 && d.num > q.UpTo/idSpan)) {
			continue
		}
		clause, args, ok := d.where(q, c)
		if !ok {
			continue
		}
		order := "ts DESC, id DESC"
		if tailing {
			clause += " AND id > ? AND id <= ?"
			hi := q.UpTo - d.num*idSpan
			if q.UpTo <= 0 {
				hi = idSpan
			}
			args = append(args, q.After-d.num*idSpan, hi)
			order = "id DESC"
		} else if q.BeforeTs > 0 {
			clause += " AND (ts < ? OR (ts = ? AND id < ?))"
			args = append(args, q.BeforeTs, q.BeforeTs, q.BeforeID-d.num*idSpan)
		}
		args = append(args, q.Limit-len(out))
		lines, err := d.query(`SELECT `+lineCols+` FROM lines WHERE `+clause+` ORDER BY `+order+` LIMIT ?`, args...)
		if err != nil {
			return nil, err
		}
		out = append(out, lines...)
		if len(out) >= q.Limit {
			break
		}
	}
	return out, nil
}

func (d *day) query(sqlText string, args ...any) ([]Line, error) {
	rows, err := d.db.Query(sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Line
	d.mu.RLock()
	defer d.mu.RUnlock()
	for rows.Next() {
		var l Line
		var stream int64
		var level int
		var attrs string
		var pattern uint32
		if err := rows.Scan(&l.ID, &l.Ts, &stream, &level, &l.Message, &attrs, &pattern); err != nil {
			return nil, err
		}
		if pattern != 0 {
			l.Pattern = PatternName(pattern)
		}
		l.ID += d.num * idSpan
		l.Level = levelName(level)
		if st := d.byID[stream]; st != nil {
			l.Host, l.Source, l.Tags = st.Host, st.Source, st.Tags
		}
		if attrs != "" {
			_ = json.Unmarshal([]byte(attrs), &l.Attrs)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// Bucket counts lines per level in one time slot; Counts follows Levels.
type Bucket struct {
	Ts     int64
	Counts [5]int
}

// Histogram counts matching lines per step-millisecond bucket. It returns
// every bucket in the range, empty ones included.
func (s *Store) Histogram(q Query, step int64) ([]Bucket, error) {
	q.From -= q.From % step
	n := (q.To - q.From + step - 1) / step
	if n <= 0 || n > 2000 {
		return nil, fmt.Errorf("%w: too many buckets", ErrInvalid)
	}
	out := make([]Bucket, n)
	for i := range out {
		out[i].Ts = q.From + int64(i)*step
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q)
	if err != nil {
		return nil, err
	}
	for _, p := range s.parts(q, c, step%minuteMs == 0) {
		sel := `SELECT (ts - ?) / ?, level, count(*) FROM lines WHERE ` + p.clause + ` GROUP BY 1, 2`
		if p.totals {
			sel = `SELECT (minute * 60000 - ?) / ?, level, lines FROM totals WHERE ` + p.clause
		}
		rows, err := p.d.db.Query(sel, append([]any{q.From, step}, p.args...)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var b int64
			var level, c int
			if err := rows.Scan(&b, &level, &c); err != nil {
				rows.Close()
				return nil, err
			}
			if b >= 0 && b < n && level >= 0 && level < len(Levels) {
				out[b].Counts[level] += c
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Count returns how many lines match q.
func (s *Store) Count(q Query) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, p := range s.parts(q, c, true) {
		sel := `SELECT count(*) FROM lines WHERE ` + p.clause
		if p.totals {
			sel = `SELECT coalesce(sum(lines), 0) FROM totals WHERE ` + p.clause
		}
		var n int
		if err := p.d.db.QueryRow(sel, p.args...).Scan(&n); err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// Check reports whether q's search text can be read, without running it.
func (s *Store) Check(q Query) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, err := s.compile(q)
	return err
}

// Context returns up to n lines before and after a line from the same
// stream, oldest first, so a match can be read where it happened.
func (s *Store) Context(id int64, n int) ([]Line, error) {
	n = min(max(n, 1), 200)
	s.mu.RLock()
	defer s.mu.RUnlock()
	d := s.days[id/idSpan]
	if d == nil {
		return nil, nil
	}
	local := id % idSpan
	var ts, stream int64
	if err := d.db.QueryRow(`SELECT ts, stream FROM lines WHERE id = ?`, local).Scan(&ts, &stream); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	cols := `SELECT ` + lineCols + ` FROM lines WHERE stream = ? AND `
	before, err := d.query(cols+`(ts < ? OR (ts = ? AND id < ?)) ORDER BY ts DESC, id DESC LIMIT ?`, stream, ts, ts, local, n)
	if err != nil {
		return nil, err
	}
	after, err := d.query(cols+`(ts > ? OR (ts = ? AND id >= ?)) ORDER BY ts, id LIMIT ?`, stream, ts, ts, local, n+1)
	if err != nil {
		return nil, err
	}
	slices.Reverse(before)
	return append(before, after...), nil
}

// Facets lists the hosts, sources, tags and fields with lines in
// [from, to). Fields come most common first.
type Facets struct {
	Hosts   []string `json:"hosts"`
	Sources []string `json:"sources"`
	Tags    []string `json:"tags"`
	Fields  []string `json:"fields"`
	Bytes   int64    `json:"bytes"`
	Days    int      `json:"days"`
}

func (s *Store) Facets(from, to int64) Facets {
	s.mu.RLock()
	defer s.mu.RUnlock()
	hosts, sources, tags := map[string]bool{}, map[string]bool{}, map[string]bool{}
	fields := map[string]int{}
	for _, d := range s.daysIn(from, to) {
		d.mu.RLock()
		for _, st := range d.streams {
			hosts[st.Host] = true
			sources[st.Source] = true
			for k := range st.Tags {
				tags[k] = true
			}
		}
		for k, n := range d.fields {
			if k != logparse.DroppedAttrs {
				fields[k] += n
			}
		}
		d.mu.RUnlock()
	}
	f := Facets{Hosts: sortedKeys(hosts), Sources: sortedKeys(sources), Tags: sortedKeys(tags), Days: len(s.days)}
	for k := range fields {
		f.Fields = append(f.Fields, k)
	}
	sort.Slice(f.Fields, func(i, j int) bool {
		a, b := f.Fields[i], f.Fields[j]
		if fields[a] != fields[b] {
			return fields[a] > fields[b]
		}
		return a < b
	})
	if len(f.Fields) > 200 {
		f.Fields = f.Fields[:200]
	}
	for num := range s.days {
		f.Bytes += s.fileSize(num)
	}
	return f
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

// Prune deletes day files that are entirely older than the retention
// window, then the oldest days until the total fits maxBytes (0 means no
// limit). Today's file is never deleted. It returns the days removed.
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
		if err := s.drop(num); err != nil {
			return removed, err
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

func (s *Store) drop(num int64) error {
	if d := s.days[num]; d != nil {
		d.db.Close()
		delete(s.days, num)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(s.path(num) + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// DeleteHost removes a host's lines from every day.
func (s *Store) DeleteHost(host string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.days {
		d.mu.Lock()
		var ids []string
		for key, st := range d.streams {
			if st.Host == host {
				ids = append(ids, fmt.Sprint(st.ID))
				delete(d.streams, key)
				delete(d.byID, st.ID)
			}
		}
		d.mu.Unlock()
		if len(ids) == 0 {
			continue
		}
		if err := d.deleteStreams(strings.Join(ids, ",")); err != nil {
			return err
		}
	}
	return nil
}

// deleteStreams deletes streams and their lines, all or nothing, so the
// totals never disagree with the lines. in is a list of stream IDs.
func (d *day) deleteStreams(in string) error {
	tx, err := d.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`DELETE FROM lines_fts WHERE rowid IN (SELECT id FROM lines WHERE stream IN (` + in + `))`,
		`DELETE FROM lines WHERE stream IN (` + in + `)`,
		`DELETE FROM streams WHERE id IN (` + in + `)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	if err := dropTotals(tx, in); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return d.loadCounted() // new lines can reuse the IDs of deleted ones
}
