// Package store keeps hosts, series and points in a single SQLite file.
//
// A series is one (metric, host, tags) combination. Series metadata and the
// newest point of every series live in memory, so dashboards and alerting
// never scan the points table to answer "what's the value right now".
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stravanlabs/logging-camp/internal/model"
	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS hosts (
	name       TEXT PRIMARY KEY,
	first_seen INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	tags       TEXT NOT NULL DEFAULT '{}',
	meta       TEXT NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS series (
	id     INTEGER PRIMARY KEY,
	metric TEXT NOT NULL,
	host   TEXT NOT NULL,
	tags   TEXT NOT NULL DEFAULT '',
	UNIQUE (metric, host, tags)
);
CREATE TABLE IF NOT EXISTS points (
	series_id INTEGER NOT NULL,
	ts        INTEGER NOT NULL,
	value     REAL NOT NULL,
	PRIMARY KEY (series_id, ts)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS points_ts ON points (ts);
CREATE TABLE IF NOT EXISTS saved_searches (
	id      INTEGER PRIMARY KEY,
	name    TEXT NOT NULL UNIQUE,
	query   TEXT NOT NULL DEFAULT '',
	host    TEXT NOT NULL DEFAULT '',
	source  TEXT NOT NULL DEFAULT '',
	levels  TEXT NOT NULL DEFAULT '',
	view    TEXT NOT NULL DEFAULT '',
	alert   TEXT NOT NULL DEFAULT '', -- JSON SearchAlert, or empty
	created INTEGER NOT NULL,
	split   INTEGER NOT NULL DEFAULT 0 -- when an upgrade split its pattern
);
CREATE TABLE IF NOT EXISTS events (
	id      INTEGER PRIMARY KEY,
	ts      INTEGER NOT NULL,
	kind    TEXT NOT NULL,
	title   TEXT NOT NULL,
	host    TEXT NOT NULL DEFAULT '',
	service TEXT NOT NULL DEFAULT '',
	tags    TEXT NOT NULL DEFAULT '',
	auto    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS events_ts ON events (ts);
CREATE TABLE IF NOT EXISTS silences (
	id      INTEGER PRIMARY KEY,
	rule    TEXT NOT NULL,
	host    TEXT NOT NULL DEFAULT '',
	until   INTEGER NOT NULL,
	created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS incidents (
	id       INTEGER PRIMARY KEY,
	key      TEXT NOT NULL,
	rule     TEXT NOT NULL,
	host     TEXT NOT NULL DEFAULT '',
	fired    INTEGER NOT NULL,
	resolved INTEGER NOT NULL DEFAULT 0, -- 0 while firing
	muted    INTEGER NOT NULL DEFAULT 0, -- nobody was told
	detail   TEXT NOT NULL DEFAULT '{}'  -- JSON of the alert as it fired
);
CREATE INDEX IF NOT EXISTS incidents_fired ON incidents (fired);
CREATE TABLE IF NOT EXISTS checks (
	id       INTEGER PRIMARY KEY,
	name     TEXT NOT NULL UNIQUE,
	url      TEXT NOT NULL,
	every    INTEGER NOT NULL,           -- seconds between checks
	expect   INTEGER NOT NULL DEFAULT 0, -- HTTP status, or 0 for any below 400
	contains TEXT NOT NULL DEFAULT '',
	created  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS check_results (
	check_id     INTEGER NOT NULL,
	ts           INTEGER NOT NULL,
	ok           INTEGER NOT NULL,
	ms           REAL NOT NULL,
	code         INTEGER NOT NULL DEFAULT 0,
	error        TEXT NOT NULL DEFAULT '',
	cert_expires INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS check_results_ts ON check_results (check_id, ts);
CREATE TABLE IF NOT EXISTS pins (
	id      INTEGER PRIMARY KEY,
	title   TEXT NOT NULL,
	kind    TEXT NOT NULL,
	params  TEXT NOT NULL, -- JSON: the source page's URL parameters
	created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS versions (
	service TEXT NOT NULL,
	env     TEXT NOT NULL,
	version TEXT NOT NULL,
	seen    INTEGER NOT NULL,
	PRIMARY KEY (service, env)
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`

type Series struct {
	ID     int64             `json:"-"`
	Metric string            `json:"metric"`
	Host   string            `json:"host"`
	Tags   map[string]string `json:"tags,omitempty"`
	key    string
}

type Host struct {
	Name      string            `json:"name"`
	FirstSeen int64             `json:"first_seen"`
	LastSeen  int64             `json:"last_seen"`
	Tags      map[string]string `json:"tags,omitempty"`
	Meta      model.HostMeta    `json:"meta"`
}

type Sample struct {
	Ts    int64   `json:"ts"`
	Value float64 `json:"value"`
}

type Store struct {
	db *sql.DB

	hostLimit atomic.Int64 // see SetHostLimit

	// writeMu serialises writers (ingest, prune, delete). SQLite only allows
	// one writer at a time anyway; this keeps the caches in step with it.
	writeMu sync.Mutex

	mu      sync.RWMutex
	ids     map[string]int64 // series key -> id
	perHost map[string]int   // how many series each host has
	series  map[int64]*Series
	latest  map[int64]Sample
	hosts   map[string]*Host
	// versions is the last version each app reported, keyed by service
	// and env, to notice deploys.
	versions map[string]string
}

func Open(file string) (*Store, error) {
	dsn := "file:" + file + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: create schema: %w", err)
	}
	if err := addColumns(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: add columns: %w", err)
	}
	s := &Store{
		db:      db,
		ids:     map[string]int64{},
		perHost: map[string]int{},
		series:  map[int64]*Series{},
		latest:  map[int64]Sample{},
		hosts:   map[string]*Host{},

		versions: map[string]string{},
	}
	if err = s.load(); err == nil {
		err = s.loadVersions()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// addColumns brings a file written by an older version up to date with
// columns added since.
func addColumns(db *sql.DB) error {
	for _, c := range []struct{ table, col, def string }{
		{"saved_searches", "split", "INTEGER NOT NULL DEFAULT 0"},
	} {
		var has bool
		if err := db.QueryRow(`SELECT count(*) > 0 FROM pragma_table_info(?) WHERE name = ?`, c.table, c.col).Scan(&has); err != nil {
			return err
		}
		if !has {
			if _, err := db.Exec(`ALTER TABLE ` + c.table + ` ADD COLUMN ` + c.col + ` ` + c.def); err != nil {
				return err
			}
		}
	}
	return nil
}

func seriesKey(metric, host, tags string) string { return metric + "\x00" + host + "\x00" + tags }

func (s *Store) load() error {
	rows, err := s.db.Query(`SELECT name, first_seen, last_seen, tags, meta FROM hosts`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var h Host
		var tags, meta string
		if err := rows.Scan(&h.Name, &h.FirstSeen, &h.LastSeen, &tags, &meta); err != nil {
			rows.Close()
			return err
		}
		_ = json.Unmarshal([]byte(tags), &h.Tags)
		_ = json.Unmarshal([]byte(meta), &h.Meta)
		s.hosts[h.Name] = &h
	}
	rows.Close()

	rows, err = s.db.Query(`SELECT id, metric, host, tags FROM series`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var sr Series
		var tags string
		if err := rows.Scan(&sr.ID, &sr.Metric, &sr.Host, &tags); err != nil {
			rows.Close()
			return err
		}
		sr.Tags = model.ParseTags(tags)
		sr.key = seriesKey(sr.Metric, sr.Host, tags)
		s.ids[sr.key] = sr.ID
		s.series[sr.ID] = &sr
		s.perHost[sr.Host]++
	}
	rows.Close()

	stmt, err := s.db.Prepare(`SELECT ts, value FROM points WHERE series_id = ? ORDER BY ts DESC LIMIT 1`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for id := range s.series {
		var smp Sample
		if err := stmt.QueryRow(id).Scan(&smp.Ts, &smp.Value); err == nil {
			s.latest[id] = smp
		}
	}
	return nil
}

var ErrInvalid = errors.New("invalid payload")

// SetHostLimit sets how many machines may run the agent, or 0 for any number.
func (s *Store) SetHostLimit(n int) { s.hostLimit.Store(int64(n)) }

// ErrHostLimit means a machine's agent was turned away because as many others
// as the limit allows are already reporting.
var ErrHostLimit = errors.New("host limit reached")

// hostSlot is how long a silent machine still counts toward the limit, so a
// replaced server makes room for the new one.
const hostSlot = time.Hour

// AgentHosts counts the machines whose agent reported within the last hour.
// Names that only apps or scripts send data under don't count.
func (s *Store) AgentHosts(now time.Time) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.agentHosts(now)
}

func (s *Store) agentHosts(now time.Time) int {
	cutoff, n := now.Add(-hostSlot).Unix(), 0
	for _, h := range s.hosts {
		if h.Meta.AgentVersion != "" && h.LastSeen > cutoff {
			n++
		}
	}
	return n
}

// HostAllowed reports whether the agent on this machine may send data. A
// machine the server already knows always may, so reaching the limit, or
// losing a license, never stops monitoring that was working.
func (s *Store) HostAllowed(name string, now time.Time) bool {
	limit := int(s.hostLimit.Load())
	if limit <= 0 {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if h, ok := s.hosts[name]; ok && h.Meta.AgentVersion != "" {
		return true
	}
	return s.agentHosts(now) < limit
}

// Ingest stores one payload and returns how many points were accepted.
// Points with a bad metric name, bad tags or a non-finite value are skipped
// rather than failing the whole batch.
// Series details live in memory, so without a limit a sender could make
// one series per random tag value until the server ran out of memory.
// Points that would start a series past either limit are rejected. A host's
// own metrics are a few hundred series.
var (
	maxSeriesPerHost = 10_000
	maxSeries        = 250_000
)

func (s *Store) Ingest(p model.Payload, now time.Time) (int, error) {
	if !model.ValidName(p.Host) {
		return 0, fmt.Errorf("%w: host %q", ErrInvalid, p.Host)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	// Checked under writeMu, so two new machines can't both take the last place.
	if p.Meta != nil && p.Meta.AgentVersion != "" && !s.HostAllowed(p.Host, now) {
		return 0, ErrHostLimit
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	nowTs := now.Unix()
	host := s.hostSnapshot(p.Host)
	prevBoot := int64(0)
	if host.LastSeen > 0 && host.Meta.UptimeSeconds > 0 {
		prevBoot = host.LastSeen - host.Meta.UptimeSeconds
	}
	if host.FirstSeen == 0 {
		host.FirstSeen = nowTs
	}
	host.LastSeen = nowTs
	if p.Tags != nil {
		host.Tags = p.Tags
	}
	if p.Meta != nil {
		host.Meta = *p.Meta
	}
	// A host that booted after it last reported has restarted. Uptime is
	// read at slightly different moments each time, so a little drift is
	// ignored.
	if p.Meta != nil && p.Meta.UptimeSeconds > 0 && prevBoot > 0 {
		if boot := nowTs - p.Meta.UptimeSeconds; boot > prevBoot+120 {
			e := Event{Ts: boot, Kind: "restart", Host: host.Name, Auto: true, Title: host.Name + " restarted"}
			if err := insertEvent(tx, &e); err != nil {
				return 0, err
			}
		}
	}
	tagsJSON, _ := json.Marshal(host.Tags)
	metaJSON, _ := json.Marshal(host.Meta)
	if _, err := tx.Exec(`INSERT INTO hosts (name, first_seen, last_seen, tags, meta) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET last_seen = excluded.last_seen, tags = excluded.tags, meta = excluded.meta`,
		host.Name, host.FirstSeen, host.LastSeen, string(tagsJSON), string(metaJSON)); err != nil {
		return 0, err
	}

	insSeries, err := tx.Prepare(`INSERT INTO series (metric, host, tags) VALUES (?, ?, ?)
		ON CONFLICT (metric, host, tags) DO UPDATE SET metric = excluded.metric RETURNING id`)
	if err != nil {
		return 0, err
	}
	defer insSeries.Close()
	insPoint, err := tx.Prepare(`INSERT OR REPLACE INTO points (series_id, ts, value) VALUES (?, ?, ?)`)
	if err != nil {
		return 0, err
	}
	defer insPoint.Close()

	newSeries := map[int64]*Series{}
	newIDs := map[string]int64{}
	newLatest := map[int64]Sample{}
	accepted := 0
	s.mu.RLock()
	hostSeries, allSeries := s.perHost[p.Host], len(s.series)
	s.mu.RUnlock()
	for _, pt := range p.Points {
		if !model.ValidName(pt.Metric) || math.IsNaN(pt.Value) || math.IsInf(pt.Value, 0) {
			continue
		}
		ts := pt.Ts
		if ts == 0 {
			ts = nowTs
		}
		// Refuse points from the far future; a skewed clock would otherwise
		// pin "latest" to a value that never updates.
		if ts > nowTs+300 {
			continue
		}
		clean, ok := model.CleanTags(pt.Tags)
		if !ok {
			continue
		}
		tags := model.FormatTags(clean)
		key := seriesKey(pt.Metric, p.Host, tags)
		id, ok := s.lookupID(key)
		if !ok {
			id, ok = newIDs[key]
		}
		if !ok {
			if hostSeries+len(newSeries) >= maxSeriesPerHost || allSeries+len(newSeries) >= maxSeries {
				continue
			}
			if err := insSeries.QueryRow(pt.Metric, p.Host, tags).Scan(&id); err != nil {
				return 0, err
			}
			newIDs[key] = id
			newSeries[id] = &Series{ID: id, Metric: pt.Metric, Host: p.Host, Tags: clean, key: key}
		}
		if _, err := insPoint.Exec(id, ts, pt.Value); err != nil {
			return 0, err
		}
		if cur, ok := newLatest[id]; !ok || ts >= cur.Ts {
			newLatest[id] = Sample{Ts: ts, Value: pt.Value}
		}
		accepted++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}

	s.mu.Lock()
	s.hosts[host.Name] = &host
	for id, sr := range newSeries {
		s.ids[sr.key] = id
		s.series[id] = sr
	}
	s.perHost[p.Host] += len(newSeries)
	for id, smp := range newLatest {
		if cur, ok := s.latest[id]; !ok || smp.Ts >= cur.Ts {
			s.latest[id] = smp
		}
	}
	s.mu.Unlock()
	return accepted, nil
}

func (s *Store) lookupID(key string) (int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id, ok := s.ids[key]
	return id, ok
}

func (s *Store) hostSnapshot(name string) Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if h, ok := s.hosts[name]; ok {
		return *h
	}
	return Host{Name: name}
}

// Hosts returns every known host, sorted by name.
func (s *Store) Hosts() []Host {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Host, 0, len(s.hosts))
	for _, h := range s.hosts {
		out = append(out, *h)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Store) Host(name string) (Host, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	h, ok := s.hosts[name]
	if !ok {
		return Host{}, false
	}
	return *h, true
}

// MetricInfo summarises one metric name across all hosts.
type MetricInfo struct {
	Name    string   `json:"name"`
	Series  int      `json:"series"`
	TagKeys []string `json:"tag_keys,omitempty"`
}

func (s *Store) Metrics() []MetricInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	byName := map[string]*MetricInfo{}
	keys := map[string]map[string]bool{}
	for _, sr := range s.series {
		mi, ok := byName[sr.Metric]
		if !ok {
			mi = &MetricInfo{Name: sr.Metric}
			byName[sr.Metric] = mi
			keys[sr.Metric] = map[string]bool{}
		}
		mi.Series++
		for k := range sr.Tags {
			keys[sr.Metric][k] = true
		}
	}
	out := make([]MetricInfo, 0, len(byName))
	for name, mi := range byName {
		for k := range keys[name] {
			mi.TagKeys = append(mi.TagKeys, k)
		}
		sort.Strings(mi.TagKeys)
		out = append(out, *mi)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Filter selects series. Host is a glob ("web-*"); empty matches every host.
// Every entry in Tags must match exactly; a value of "*" only requires the
// key to be present.
type Filter struct {
	Metric string
	Host   string
	Tags   map[string]string
}

func (f Filter) match(sr *Series) bool {
	if sr.Metric != f.Metric {
		return false
	}
	if f.Host != "" && f.Host != "*" {
		if ok, _ := path.Match(f.Host, sr.Host); !ok {
			return false
		}
	}
	for k, want := range f.Tags {
		got, ok := sr.Tags[k]
		if !ok || (want != "*" && got != want) {
			return false
		}
	}
	return true
}

func (s *Store) matching(f Filter) []*Series {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []*Series
	for _, sr := range s.series {
		if f.match(sr) {
			out = append(out, sr)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// LatestValue is the newest sample of one series.
type LatestValue struct {
	Series
	Sample
}

func (s *Store) Latest(f Filter) []LatestValue {
	matched := s.matching(f)
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]LatestValue, 0, len(matched))
	for _, sr := range matched {
		if smp, ok := s.latest[sr.ID]; ok {
			out = append(out, LatestValue{Series: *sr, Sample: smp})
		}
	}
	return out
}

type Query struct {
	Filter
	From, To int64  // unix seconds, inclusive
	Step     int64  // bucket width in seconds; 0 picks one
	Agg      string // avg, max, min or sum, applied within each bucket
	// By merges series that share these dimensions ("host" or a tag key)
	// into one, combining them with Agg. Nil keeps every series separate.
	// An empty, non-nil slice merges everything into a single series.
	By []string
}

type Result struct {
	Metric string            `json:"metric"`
	Group  map[string]string `json:"group"`
	Points [][2]float64      `json:"points"` // [ts, value]
}

const maxQuerySeries = 500

var aggSQL = map[string]string{"avg": "AVG", "max": "MAX", "min": "MIN", "sum": "SUM"}

// AutoStep picks a bucket width that gives roughly 300 points per chart,
// snapped to a familiar interval.
func AutoStep(from, to int64) int64 {
	want := (to - from) / 300
	for _, s := range []int64{10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 21600, 43200, 86400} {
		if s >= want {
			return s
		}
	}
	return 86400
}

func (s *Store) Query(q Query) ([]Result, error) {
	if q.Agg == "" {
		q.Agg = "avg"
	}
	fn, ok := aggSQL[q.Agg]
	if !ok {
		return nil, fmt.Errorf("%w: agg must be avg, max, min or sum", ErrInvalid)
	}
	if q.To <= 0 {
		q.To = time.Now().Unix()
	}
	if q.From <= 0 || q.From >= q.To {
		q.From = q.To - 3600
	}
	if q.Step <= 0 {
		q.Step = AutoStep(q.From, q.To)
	}
	// Start on a bucket boundary so the first bucket isn't stamped before From.
	q.From -= q.From % q.Step
	matched := s.matching(q.Filter)
	if len(matched) == 0 {
		return []Result{}, nil
	}
	if len(matched) > maxQuerySeries {
		return nil, fmt.Errorf("%w: query matches %d series (max %d); narrow it with host or tags", ErrInvalid, len(matched), maxQuerySeries)
	}

	args := make([]any, 0, len(matched)+4)
	args = append(args, q.Step, q.Step)
	ph := make([]string, len(matched))
	byID := make(map[int64]*Series, len(matched))
	for i, sr := range matched {
		ph[i] = "?"
		args = append(args, sr.ID)
		byID[sr.ID] = sr
	}
	args = append(args, q.From, q.To)
	rows, err := s.db.Query(`SELECT series_id, (ts / ?) * ? AS b, `+fn+`(value) FROM points
		WHERE series_id IN (`+strings.Join(ph, ",")+`) AND ts >= ? AND ts <= ?
		GROUP BY series_id, b ORDER BY series_id, b`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	perSeries := map[int64][][2]float64{}
	for rows.Next() {
		var id, b int64
		var v float64
		if err := rows.Scan(&id, &b, &v); err != nil {
			return nil, err
		}
		perSeries[id] = append(perSeries[id], [2]float64{float64(b), v})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	if q.By == nil {
		out := make([]Result, 0, len(matched))
		for _, sr := range matched {
			pts := perSeries[sr.ID]
			if len(pts) == 0 {
				continue
			}
			g := map[string]string{"host": sr.Host}
			for k, v := range sr.Tags {
				g[k] = v
			}
			out = append(out, Result{Metric: q.Metric, Group: g, Points: pts})
		}
		return out, nil
	}
	return merge(q, matched, perSeries), nil
}

// merge folds bucketed series together by group. Buckets are combined with
// the same aggregation used inside them, so "sum" adds hosts together and
// "max" takes the worst host.
func merge(q Query, matched []*Series, perSeries map[int64][][2]float64) []Result {
	type acc struct {
		group map[string]string
		vals  map[int64][]float64
	}
	groups := map[string]*acc{}
	var order []string
	for _, sr := range matched {
		pts := perSeries[sr.ID]
		if len(pts) == 0 {
			continue
		}
		g := map[string]string{}
		for _, dim := range q.By {
			if dim == "host" {
				g["host"] = sr.Host
			} else {
				g[dim] = sr.Tags[dim]
			}
		}
		key := model.FormatTags(g)
		a, ok := groups[key]
		if !ok {
			a = &acc{group: g, vals: map[int64][]float64{}}
			groups[key] = a
			order = append(order, key)
		}
		for _, p := range pts {
			a.vals[int64(p[0])] = append(a.vals[int64(p[0])], p[1])
		}
	}
	sort.Strings(order)
	out := make([]Result, 0, len(order))
	for _, key := range order {
		a := groups[key]
		buckets := make([]int64, 0, len(a.vals))
		for b := range a.vals {
			buckets = append(buckets, b)
		}
		sort.Slice(buckets, func(i, j int) bool { return buckets[i] < buckets[j] })
		pts := make([][2]float64, len(buckets))
		for i, b := range buckets {
			pts[i] = [2]float64{float64(b), combine(q.Agg, a.vals[b])}
		}
		out = append(out, Result{Metric: q.Metric, Group: a.group, Points: pts})
	}
	return out
}

func combine(agg string, vs []float64) float64 {
	r := vs[0]
	for _, v := range vs[1:] {
		switch agg {
		case "max":
			r = math.Max(r, v)
		case "min":
			r = math.Min(r, v)
		default:
			r += v
		}
	}
	if agg == "avg" {
		r /= float64(len(vs))
	}
	return r
}

// Prune deletes points older than cutoff, then forgets hosts that have been
// silent since before it, along with their series.
func (s *Store) Prune(cutoff int64) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM points WHERE ts < ?`, cutoff)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	for _, q := range []string{
		`DELETE FROM events WHERE ts < ?`,
		`DELETE FROM incidents WHERE resolved > 0 AND resolved < ?`,
		`DELETE FROM silences WHERE until < ?`,
		`DELETE FROM check_results WHERE ts < ?`,
	} {
		if _, err := s.db.Exec(q, cutoff); err != nil {
			return n, err
		}
	}

	var stale []string
	s.mu.RLock()
	for name, h := range s.hosts {
		if h.LastSeen < cutoff {
			stale = append(stale, name)
		}
	}
	s.mu.RUnlock()
	for _, name := range stale {
		if err := s.deleteHostLocked(name); err != nil {
			return n, err
		}
	}
	return n, nil
}

// DeleteHost removes a host and all of its data, for decommissioned
// machines that would otherwise sit in the list as "down".
func (s *Store) DeleteHost(name string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.deleteHostLocked(name)
}

func (s *Store) deleteHostLocked(name string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM points WHERE series_id IN (SELECT id FROM series WHERE host = ?)`, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM series WHERE host = ?`, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM hosts WHERE name = ?`, name); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM events WHERE host = ?`, name); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.hosts, name)
	delete(s.perHost, name)
	for id, sr := range s.series {
		if sr.Host == name {
			delete(s.series, id)
			delete(s.ids, sr.key)
			delete(s.latest, id)
		}
	}
	return nil
}
