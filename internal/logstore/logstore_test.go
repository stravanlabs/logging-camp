package logstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/model"
)

// noon on 2026-10-21 UTC, so "yesterday" is a different day file.
var noon = time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func msgs(lines []Line) string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Message)
	}
	return strings.Join(out, "|")
}

func seed(t *testing.T, s *Store) {
	t.Helper()
	ingest := func(p model.LogPayload) {
		t.Helper()
		if _, err := s.Ingest(p, noon); err != nil {
			t.Fatal(err)
		}
	}
	ingest(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Lines: []model.LogLine{
		{Ts: ms(noon.Add(-25 * time.Hour)), Source: "nginx", Message: "yesterday GET /health 200"},
		{Ts: ms(noon.Add(-3 * time.Minute)), Source: "laravel", Message: "[2026-10-21 11:57:00] production.ERROR: SQLSTATE[23000]: Integrity constraint violation"},
		{Ts: ms(noon.Add(-2 * time.Minute)), Source: "laravel", Level: "warning", Message: "Slow query took 2.3s", Attrs: map[string]string{"request_id": "req-8f2a"}},
		{Ts: ms(noon.Add(-1 * time.Minute)), Source: "nginx", Message: `10.0.0.1 - - [21/Oct/2026:11:59:00 +0000] "GET /checkout HTTP/1.1" 502 157`},
	}})
	ingest(model.LogPayload{Host: "db-1", Lines: []model.LogLine{
		{Ts: ms(noon.Add(-90 * time.Second)), Source: "postgres", Message: "connection refused by peer"},
		{Ts: ms(noon.Add(-30 * time.Second)), Source: "postgres", Message: "checkpoint complete"},
	}})
}

func TestSearch(t *testing.T) {
	s := open(t, t.TempDir())
	seed(t, s)
	all := Query{From: ms(noon.Add(-48 * time.Hour)), To: ms(noon) + 1}

	if got := msgs(must(s.Search(all))); !strings.HasPrefix(got, "checkpoint complete|") || !strings.HasSuffix(got, "|yesterday GET /health 200") {
		t.Errorf("newest first across days: %s", got)
	}
	cases := []struct {
		name string
		q    func(Query) Query
		want string
	}{
		{"prefix word", func(q Query) Query { q.Text = "integr"; return q }, "SQLSTATE"},
		{"code with punctuation", func(q Query) Query { q.Text = "SQLSTATE[23000]"; return q }, "SQLSTATE"},
		{"phrase", func(q Query) Query { q.Text = `"connection refused"`; return q }, "connection refused by peer"},
		{"exclude", func(q Query) Query { q.Text = "-get -sqlstate -slow"; q.Host = "web-*"; return q }, ""},
		{"attrs are searchable", func(q Query) Query { q.Text = "req-8f2a"; return q }, "Slow query took 2.3s"},
		{"host glob", func(q Query) Query { q.Host = "db-*"; return q }, "checkpoint complete|connection refused by peer"},
		{"source", func(q Query) Query { q.Source = "nginx"; q.From = ms(noon.Add(-time.Hour)); return q }, "502"},
		{"source glob spans slashes", func(q Query) Query { q.Source = "*ravel*"; q.Host = "web-?"; q.Levels = []string{"error"}; return q }, "SQLSTATE"},
		{"payload tags merge in", func(q Query) Query { q.Tags = map[string]string{"env": "prod"}; q.Levels = []string{"warn"}; return q }, "Slow query"},
		{"level guessed from access log", func(q Query) Query { q.Levels = []string{"error"}; return q }, "502|SQLSTATE"},
		{"no level is other", func(q Query) Query { q.Levels = []string{"other"}; q.Host = "db-1"; return q }, "checkpoint complete|connection refused by peer"},
	}
	for _, c := range cases {
		got := msgs(must(s.Search(c.q(all))))
		if c.want == "" && got != "" || c.want != "" && !containsInOrder(got, strings.Split(c.want, "|")) {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	// Paging: two at a time, continuing from the last line seen.
	q := all
	q.Limit = 2
	var pages []string
	for range 4 {
		page := must(s.Search(q))
		if len(page) == 0 {
			break
		}
		pages = append(pages, msgs(page))
		last := page[len(page)-1]
		q.BeforeTs, q.BeforeID = last.Ts, last.ID
	}
	if len(pages) != 3 || !strings.Contains(pages[2], "yesterday") {
		t.Errorf("pages = %q", pages)
	}
}

func TestTailHistogramContext(t *testing.T) {
	s := open(t, t.TempDir())
	seed(t, s)
	head := s.Head()
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Lines: []model.LogLine{
		{Source: "laravel", Message: "new one"}, {Source: "laravel", Message: "new two"},
	}}, noon); err != nil {
		t.Fatal(err)
	}
	q := Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1, After: head, UpTo: s.Head()}
	if got := msgs(must(s.Search(q))); got != "new two|new one" {
		t.Errorf("tail = %q", got)
	}

	hist, err := s.Histogram(Query{From: ms(noon.Add(-5 * time.Minute)), To: ms(noon) + 1}, 60_000)
	if err != nil {
		t.Fatal(err)
	}
	var total, errs int
	for _, b := range hist {
		for _, c := range b.Counts {
			total += c
		}
		errs += b.Counts[levelNum("error")]
	}
	if len(hist) != 6 || total != 7 || errs != 2 {
		t.Errorf("histogram: %d buckets, %d lines, %d errors: %+v", len(hist), total, errs, hist)
	}

	slow := must(s.Search(Query{From: 0, To: ms(noon) + 1, Text: "slow"}))[0]
	ctx := must(s.Context(slow.ID, 1))
	if got := msgs(ctx); got != "[2026-10-21 11:57:00] production.ERROR: SQLSTATE[23000]: Integrity constraint violation|Slow query took 2.3s|new one" {
		t.Errorf("context = %q", got)
	}
}

func TestIngestLimits(t *testing.T) {
	s := open(t, t.TempDir())
	n, err := s.Ingest(model.LogPayload{Host: "web-1", Lines: []model.LogLine{
		{Ts: ms(noon.Add(time.Hour)), Message: "from the future"},
		{Ts: ms(noon.Add(-8 * 24 * time.Hour)), Message: "too old"},
		{Message: "   "},
		{Message: "bad tag", Tags: map[string]string{"no spaces": "x"}},
		{Ts: noon.Unix(), Message: "seconds are fine"},
	}}, noon)
	if err != nil || n != 2 {
		t.Fatalf("accepted %d, err %v", n, err)
	}
	lines := must(s.Search(Query{From: 0, To: ms(noon) + 1}))
	if len(lines) != 2 || lines[0].Ts != ms(noon) || lines[1].Ts != ms(noon) || lines[0].Source != "app" {
		t.Errorf("lines = %+v", lines)
	}
	if _, err := s.Ingest(model.LogPayload{Host: "bad host"}, noon); err == nil {
		t.Error("bad host accepted")
	}
}

func TestReopenPruneDelete(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	for d := 0; d < 10; d++ {
		at := noon.Add(-time.Duration(d) * 24 * time.Hour)
		if _, err := s.Ingest(model.LogPayload{Host: "web-1", Lines: []model.LogLine{{Ts: ms(at), Message: "day " + at.Format("01-02")}}}, at); err != nil {
			t.Fatal(err)
		}
	}
	head := s.Head()
	s.Close()

	s = open(t, dir)
	if s.Head() != head {
		t.Errorf("head after reopen = %d, want %d", s.Head(), head)
	}
	removed, err := s.Prune(noon, 0)
	if err != nil {
		t.Fatal(err)
	}
	// Seven days of retention keeps today plus the seven before it.
	if len(removed) != 2 || removed[0] != "2026-10-12.db" {
		t.Errorf("removed %v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-10-12.db")); !os.IsNotExist(err) {
		t.Error("pruned file still on disk")
	}
	// A size cap trims the oldest days, but never today.
	if removed, _ := s.Prune(noon, 1); len(removed) != 7 {
		t.Errorf("size cap removed %v", removed)
	}
	if got := msgs(must(s.Search(Query{From: 0, To: ms(noon) + 1}))); got != "day 10-21" {
		t.Errorf("left = %q", got)
	}

	if err := s.DeleteHost("web-1"); err != nil {
		t.Fatal(err)
	}
	if got := must(s.Search(Query{From: 0, To: ms(noon) + 1, Text: "day"})); len(got) != 0 {
		t.Errorf("after delete = %+v", got)
	}
	if f := s.Facets(0, ms(noon)+1); len(f.Hosts) != 0 {
		t.Errorf("facets after delete = %+v", f)
	}
}

// A clean-up with nothing to delete must not wait for a running query,
// because every save and new query would wait behind it.
func TestPruneDoesNotWaitForQueries(t *testing.T) {
	s := open(t, t.TempDir())
	seed(t, s)
	s.mu.RLock() // held by a query for as long as it runs
	defer s.mu.RUnlock()
	done := make(chan []string, 1)
	go func() {
		removed, _ := s.Prune(noon, 1<<40)
		done <- removed
	}()
	select {
	case removed := <-done:
		if len(removed) != 0 {
			t.Errorf("removed %v", removed)
		}
	case <-time.After(5 * time.Second):
		t.Error("the clean-up waited for a query")
	}
}

func TestFTSQuery(t *testing.T) {
	got := ftsQuery(`timeout "connection refused" -healthz -"GET /" a"b *** `)
	if got.match != `"timeout"* AND "connection refused" AND "ab"*` || got.exclude != `"healthz"* OR "GET /"` {
		t.Errorf("ftsQuery = %+v", got)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func containsInOrder(s string, parts []string) bool {
	for _, p := range parts {
		i := strings.Index(s, p)
		if i < 0 {
			return false
		}
		s = s[i+len(p):]
	}
	return true
}

func TestGlobNeverPanics(t *testing.T) {
	// Long patterns once panicked in regexp.MustCompile. Now they match
	// nothing, and compile refuses them with an error.
	for _, p := range []string{strings.Repeat("*", 2_000_000), strings.Repeat("?", maxGlob+1)} {
		if re := glob(p); re == nil || re.MatchString("web-1") {
			t.Errorf("glob of %d chars should match nothing", len(p))
		}
		if re := globAny([]string{p}); re == nil || re.MatchString("web-1") {
			t.Errorf("globAny of %d chars should match nothing", len(p))
		}
		if re := globAny([]string{"web-*", p}); re == nil || !re.MatchString("web-1") {
			t.Errorf("globAny should still match through its other patterns")
		}
	}
	s := open(t, t.TempDir())
	for _, q := range []Query{{Host: strings.Repeat("*", maxGlob+1)}, {Source: strings.Repeat("a", maxGlob+1)}, {Text: "source:" + strings.Repeat("x", maxGlob+1)}} {
		if err := s.Check(q); !errors.Is(err, ErrInvalid) {
			t.Errorf("long pattern: err = %v, want ErrInvalid", err)
		}
	}
	if err := s.Check(Query{Host: "web-*", Text: "source:nginx*"}); err != nil {
		t.Errorf("normal pattern: %v", err)
	}
}

func TestStreamAndFieldLimits(t *testing.T) {
	defer func(st, f int) { maxStreamsPerDay, maxFieldNamesPerDay = st, f }(maxStreamsPerDay, maxFieldNamesPerDay)
	maxStreamsPerDay, maxFieldNamesPerDay = 3, 2
	s := open(t, t.TempDir())
	var lines []model.LogLine
	for i := range 5 {
		lines = append(lines, model.LogLine{Ts: ms(noon), Source: fmt.Sprintf("app-%d", i), Message: "hello",
			Attrs: map[string]string{fmt.Sprintf("f%d", i): "x"}})
	}
	n, err := s.Ingest(model.LogPayload{Host: "web-1", Lines: lines}, noon)
	if err != nil || n != 3 {
		t.Fatalf("5 new streams with room for 3: accepted %d (err %v), want 3", n, err)
	}
	// An existing stream still takes lines, and a known field still counts.
	n, err = s.Ingest(model.LogPayload{Host: "web-1", Lines: []model.LogLine{
		{Ts: ms(noon), Source: "app-0", Message: "again", Attrs: map[string]string{"f0": "y", "f9": "z"}},
	}}, noon)
	if err != nil || n != 1 {
		t.Fatalf("existing stream: accepted %d (err %v), want 1", n, err)
	}
	d, err := s.getDay(ms(noon)/dayMs, false)
	if err != nil || d == nil {
		t.Fatal(d, err)
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if len(d.fields) != 2 || d.fields["f0"] != 2 || d.fields["f1"] != 1 {
		t.Errorf("fields = %v, want f0:2 f1:1 and no others", d.fields)
	}
}
