package logstore

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

func TestPatterns(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	at := func(min int) int64 { return ms(noon.Add(time.Duration(min) * time.Minute)) }
	var lines []model.LogLine
	// Yesterday's noise, to compare with.
	for i := range 3 {
		lines = append(lines, model.LogLine{Ts: at(-26*60 + i), Message: fmt.Sprintf("cache hit for user %d", i)})
	}
	for i := range 6 {
		lines = append(lines, model.LogLine{Ts: at(-50 + i), Message: fmt.Sprintf("cache hit for user %d", 100+i)})
	}
	for i := range 2 {
		lines = append(lines, model.LogLine{Ts: at(-10 + i), Level: "error", Message: fmt.Sprintf("payment pay_%04x failed: card declined\n  at charge()", i+40000)})
	}
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	q := Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1}
	res, err := s.Patterns(q, 10, 6)
	if err != nil {
		t.Fatal(err)
	}
	if res.Lines != 8 || res.Groups != 2 || len(res.Patterns) != 2 {
		t.Fatalf("got %d lines in %d groups: %+v", res.Lines, res.Groups, res.Patterns)
	}
	hit, pay := res.Patterns[0], res.Patterns[1]
	if hit.Template != "cache hit for user <num>" || hit.Count != 6 || hit.New || hit.Sample != "cache hit for user 105" {
		t.Errorf("cache pattern = %+v", hit)
	}
	if pay.Template != "payment <id> failed: card declined" || pay.Count != 2 || !pay.New || pay.Level != "error" || pay.Errors != 2 {
		t.Errorf("payment pattern = %+v", pay)
	}
	if sum(hit.Trend) != 6 || len(hit.Trend) != 6 || hit.Trend[5] != 0 {
		t.Errorf("trend = %v", hit.Trend)
	}

	// pattern: in the search box narrows to one group, or leaves it out.
	count := func(text string) int {
		t.Helper()
		q := q
		q.Text = text
		got, err := s.Search(q)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		return len(got)
	}
	if n := count("pattern:" + pay.ID); n != 2 {
		t.Errorf("pattern:%s found %d lines", pay.ID, n)
	}
	if n := count("-pattern:" + pay.ID); n != 6 {
		t.Errorf("-pattern:%s found %d lines", pay.ID, n)
	}
	if got, _ := s.Search(q); got[0].Pattern != pay.ID {
		t.Errorf("line pattern = %q, want %q", got[0].Pattern, pay.ID)
	}
	if _, err := s.Search(Query{From: q.From, To: q.To, Text: "pattern:nope"}); err == nil {
		t.Error("pattern:nope should be an error")
	}
}

func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// Day files from before patterns get the column, and their lines are
// grouped in the background.
func TestPatternsGroupOldLines(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, noon.UTC().Format("2006-01-02")+".db")
	db, err := sql.Open("sqlite", "file:"+file)
	if err != nil {
		t.Fatal(err)
	}
	old := `CREATE TABLE streams (id INTEGER PRIMARY KEY, host TEXT NOT NULL, source TEXT NOT NULL, tags TEXT NOT NULL DEFAULT '', UNIQUE (host, source, tags));
CREATE TABLE lines (id INTEGER PRIMARY KEY, ts INTEGER NOT NULL, stream INTEGER NOT NULL, level INTEGER NOT NULL, message TEXT NOT NULL, attrs TEXT NOT NULL DEFAULT '');
CREATE VIRTUAL TABLE lines_fts USING fts5 (message, attrs, content='', contentless_delete=1);
INSERT INTO streams VALUES (1, 'web-1', 'app', '');`
	if _, err := db.Exec(old); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		db.Exec(`INSERT INTO lines (ts, stream, level, message) VALUES (?, 1, 2, ?)`, ms(noon)-int64(i)*1000, fmt.Sprintf("worker %d started", i))
	}
	db.Close()

	s := open(t, dir)
	q := Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1}
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := s.Patterns(q, 10, 1)
		if err != nil {
			t.Fatal(err)
		}
		if res.Lines == 5 {
			if res.Patterns[0].Template != "worker <num> started" {
				t.Errorf("template = %q", res.Patterns[0].Template)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("old lines never grouped: %+v", res)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Lines: []model.LogLine{{Ts: ms(noon), Message: "worker 9 started"}}}, noon); err != nil {
		t.Fatal(err)
	}
	res, _ := s.Patterns(q, 10, 1)
	if res.Groups != 1 || res.Patterns[0].ID != PatternName(logparse.PatternID("worker <num> started")) || res.Patterns[0].Count != 6 {
		t.Errorf("new and old lines should share a pattern: %+v", res)
	}
}

// JSON request logs that share a message split by request, as access logs
// do, so failures don't hide among successes.
func TestPatternsSplitRequests(t *testing.T) {
	s := open(t, t.TempDir())
	var lines []model.LogLine
	for i := range 6 {
		status, level := 200, "info"
		if i >= 4 {
			status, level = 500, "error"
		}
		lines = append(lines, model.LogLine{Ts: ms(noon.Add(-time.Duration(i) * time.Minute)),
			Message: fmt.Sprintf(`{"message":"request completed","level":%q,"method":"GET","path":"/api/v1/offers/%d","status":%d}`, level, i, status)})
	}
	if _, err := s.Ingest(model.LogPayload{Host: "api-1", Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	res, err := s.Patterns(Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1}, 10, 6)
	if err != nil {
		t.Fatal(err)
	}
	if res.Groups != 2 {
		t.Fatalf("got %d groups: %+v", res.Groups, res.Patterns)
	}
	ok, failed := res.Patterns[0], res.Patterns[1]
	if ok.Template != `request completed "GET /api/v1/offers/<num>" 2xx` || ok.Count != 4 || ok.Errors != 0 {
		t.Errorf("ok pattern = %+v", ok)
	}
	if failed.Template != `request completed "GET /api/v1/offers/<num>" 5xx` || failed.Count != 2 || failed.Errors != 2 {
		t.Errorf("failed pattern = %+v", failed)
	}
}
