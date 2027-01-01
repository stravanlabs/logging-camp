package logstore

import (
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/model"
)

// randomPayload is a few lines from one host, in no particular order, from
// the 50 hours before noon.
func randomPayload(r *rand.Rand) model.LogPayload {
	p := model.LogPayload{Host: fmt.Sprintf("web-%d", r.Intn(4)), Tags: map[string]string{"env": []string{"prod", "dev"}[r.Intn(2)]}}
	if r.Intn(3) == 0 {
		p.Tags["region"] = "eu"
	}
	for range 1 + r.Intn(40) {
		ago := time.Duration(r.Int63n(int64(50 * time.Hour)))
		if r.Intn(2) == 0 {
			ago = time.Duration(r.Int63n(int64(10 * time.Minute))) // busy minutes
		}
		l := model.LogLine{
			Ts: ms(noon.Add(-ago)), Source: []string{"api", "nginx", "/var/log/app.log"}[r.Intn(3)],
			Level:   []string{"", "debug", "info", "warn", "error"}[r.Intn(5)],
			Message: fmt.Sprintf([]string{"cache hit for user %d", "job %d done", "payment %d declined", "worker %d started"}[r.Intn(4)], r.Intn(1000)),
		}
		if r.Intn(4) == 0 {
			l.Attrs = map[string]string{"status": []string{"200", "500"}[r.Intn(2)]}
		}
		p.Lines = append(p.Lines, l)
	}
	return p
}

// allLines reads every stored line back, newest first.
func allLines(s *Store) []Line {
	var out []Line
	q := Query{From: 0, To: ms(noon) + 1, Limit: 1000}
	for {
		page := must(s.Search(q))
		out = append(out, page...)
		if len(page) < q.Limit {
			return out
		}
		last := page[len(page)-1]
		q.BeforeTs, q.BeforeID = last.Ts, last.ID
	}
}

// randomQuery makes a search, and the same search as a Go function.
func randomQuery(r *rand.Rand, lines []Line) (Query, func(Line) bool) {
	q := Query{To: ms(noon) + 1 - r.Int63n(3*3600_000)*int64(r.Intn(2))}
	q.From = q.To - 1 - r.Int63n([]int64{30_000, 5 * 60_000, 3600_000, 50 * 3600_000}[r.Intn(4)])
	if r.Intn(3) == 0 {
		q.From -= q.From % minuteMs
	}
	conds := []func(Line) bool{func(l Line) bool { return l.Ts >= q.From && l.Ts < q.To }}
	add := func(f func(Line) bool) { conds = append(conds, f) }
	text := func(s string) { q.Text += s + " " }
	if r.Intn(3) == 0 {
		q.Host = "web-1"
		add(func(l Line) bool { return l.Host == "web-1" })
	}
	if r.Intn(4) == 0 {
		text("-host:web-2")
		add(func(l Line) bool { return l.Host != "web-2" })
	}
	if r.Intn(4) == 0 {
		q.Source = "*n*"
		add(func(l Line) bool { return l.Source == "nginx" })
	}
	if r.Intn(4) == 0 {
		q.Tags = map[string]string{"env": "prod"}
		add(func(l Line) bool { return l.Tags["env"] == "prod" })
	}
	if r.Intn(5) == 0 { // a tag in the search box, which no line has as a field
		text("region:EU")
		add(func(l Line) bool { return l.Tags["region"] == "eu" })
	} else if r.Intn(5) == 0 {
		text("-region:eu")
		add(func(l Line) bool { return l.Tags["region"] != "eu" })
	}
	if r.Intn(4) == 0 {
		q.Levels = []string{"error", "other"}
		add(func(l Line) bool { return l.Level == "error" || l.Level == "" })
	}
	if r.Intn(4) == 0 {
		p := lines[r.Intn(len(lines))].Pattern
		if r.Intn(2) == 0 {
			text("pattern:" + p)
			add(func(l Line) bool { return l.Pattern == p })
		} else {
			text("-pattern:" + p)
			add(func(l Line) bool { return l.Pattern != p })
		}
	}
	if r.Intn(6) == 0 { // these two look inside lines
		text("status:500")
		add(func(l Line) bool { return l.Attrs["status"] == "500" })
	}
	if r.Intn(6) == 0 {
		text("-declined")
		add(func(l Line) bool { return l.Message[:3] != "pay" })
	}
	return q, func(l Line) bool {
		return !slices.ContainsFunc(conds, func(f func(Line) bool) bool { return !f(l) })
	}
}

// checkCounts compares Count, Histogram and Patterns with counting the
// stored lines one by one, over random searches.
func checkCounts(t *testing.T, s *Store, r *rand.Rand, queries int) {
	t.Helper()
	lines := allLines(s)
	for range queries {
		q, match := randomQuery(r, lines)
		name := fmt.Sprintf("%+v", q)
		want := 0
		step := []int64{10_000, 60_000, 300_000, 1_800_000, 7_200_000}[r.Intn(5)]
		if (q.To-q.From)/step > 1900 {
			step = 7_200_000
		}
		from := q.From - q.From%step
		hist := make([]Bucket, (q.To-from+step-1)/step)
		for i := range hist {
			hist[i].Ts = from + int64(i)*step
		}
		const buckets = 30
		tstep := (q.To - q.From + buckets - 1) / buckets
		pats := map[string]*PatternStat{}
		newest := map[string]int64{}
		for _, l := range lines {
			early := l // the histogram starts at a whole step
			if l.Ts >= from && l.Ts < q.From {
				early.Ts = q.From
			}
			if match(early) {
				hist[(l.Ts-from)/step].Counts[levelNum(l.Level)]++
			}
			if !match(l) {
				continue
			}
			want++
			p := pats[l.Pattern]
			if p == nil {
				p = &PatternStat{First: l.Ts, Last: l.Ts, Trend: make([]int, buckets)}
				pats[l.Pattern] = p
			}
			p.Count++
			p.First, p.Last = min(p.First, l.Ts), max(p.Last, l.Ts)
			p.Trend[(l.Ts-q.From)/tstep]++
			switch l.Level {
			case "error":
				p.Errors++
			case "warn":
				p.Warnings++
			}
			if l.ID > newest[l.Pattern] {
				newest[l.Pattern], p.Sample = l.ID, l.Message
			}
		}

		if got := must(s.Count(q)); got != want {
			t.Fatalf("%s: counted %d, want %d", name, got, want)
		}
		if got := must(s.Histogram(q, step)); !slices.Equal(got, hist) {
			t.Fatalf("%s: step %d: histogram\n got %v\nwant %v", name, step, got, hist)
		}
		res := must(s.Patterns(q, 100, buckets))
		if res.Lines != want || res.Groups != len(pats) || len(res.Patterns) != len(pats) {
			t.Fatalf("%s: patterns: %d lines in %d groups, want %d in %d", name, res.Lines, res.Groups, want, len(pats))
		}
		for _, p := range res.Patterns {
			w := pats[p.ID]
			if w == nil || p.Count != w.Count || p.Errors != w.Errors || p.Warnings != w.Warnings ||
				p.First != w.First || p.Last != w.Last || p.Sample != w.Sample {
				t.Fatalf("%s: pattern\n got %+v\nwant %+v", name, p, w)
			}
			// A minute that two buckets share is split between them by
			// guesswork, so only whole-minute buckets match exactly.
			exact := tstep < minuteMs || tstep%minuteMs == 0 && q.From%minuteMs == 0
			if sum(p.Trend) != p.Count || exact && !slices.Equal(p.Trend, w.Trend) {
				t.Fatalf("%s: trend\n got %v\nwant %v", name, p.Trend, w.Trend)
			}
		}
	}
}

// checkTotals compares the totals with adding up the lines again.
func checkTotals(t *testing.T, s *Store) {
	t.Helper()
	const agg = `ts/60000, pattern, level, count(*), min(ts), max(ts), min(id), max(id) FROM lines GROUP BY`
	const want = `SELECT stream, ` + agg + ` 1, 2, 3, 4 UNION ALL SELECT 0, ` + agg + ` 2, 3, 4`
	for _, d := range s.days {
		var wrong int
		if err := d.db.QueryRow(`SELECT (SELECT count(*) FROM (SELECT * FROM totals EXCEPT SELECT * FROM (` + want + `)))
			+ (SELECT count(*) FROM (SELECT * FROM (` + want + `) EXCEPT SELECT * FROM totals))`).Scan(&wrong); err != nil {
			t.Fatal(err)
		}
		if wrong != 0 || !d.counted.Load() {
			t.Errorf("day %d: %d rows of totals are wrong (complete: %v)", d.num, wrong, d.counted.Load())
		}
	}
}

func ingestRandom(t *testing.T, s *Store, r *rand.Rand, payloads int) {
	t.Helper()
	for range payloads {
		if _, err := s.Ingest(randomPayload(r), noon); err != nil {
			t.Fatal(err)
		}
	}
}

func waitCounted(t *testing.T, s *Store) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		done := true
		for _, d := range s.days {
			done = done && d.counted.Load()
		}
		if done {
			return
		}
	}
	t.Fatal("old lines never counted")
}

func TestTotalsMatchLines(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(1))
	s := open(t, t.TempDir())
	ingestRandom(t, s, r, 60)
	checkTotals(t, s)
	checkCounts(t, s, r, 150)

	if err := s.DeleteHost("web-1"); err != nil {
		t.Fatal(err)
	}
	checkTotals(t, s)
	checkCounts(t, s, r, 30)
	ingestRandom(t, s, r, 20) // web-1 comes back
	checkTotals(t, s)
	checkCounts(t, s, r, 30)
}

// A file from a version without totals gets them in the background. Until
// then, and while new lines arrive, every answer is still right.
func TestTotalsCatchUp(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(2))
	dir := t.TempDir()
	s := open(t, dir)
	ingestRandom(t, s, r, 40)
	for _, d := range s.days {
		if _, err := d.db.Exec(`DELETE FROM totals`); err != nil {
			t.Fatal(err)
		}
		if err := d.loadCounted(); err != nil {
			t.Fatal(err)
		}
		if d.counted.Load() {
			t.Fatal("a file with no totals counts as complete")
		}
	}
	checkCounts(t, s, r, 30)
	for i := 0; ; i++ {
		more, err := s.countBatch(100)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			break
		}
		switch i {
		case 2:
			ingestRandom(t, s, r, 5)
		case 4:
			if err := s.DeleteHost("web-3"); err != nil {
				t.Fatal(err)
			}
		}
		checkCounts(t, s, r, 5)
	}
	checkTotals(t, s)
	checkCounts(t, s, r, 30)

	// Going back to 1.0.0 for a while adds lines without totals. Opening
	// the file again notices, and counts only those.
	for _, d := range s.days {
		d.counted.Store(false)
	}
	ingestRandom(t, s, r, 20)
	s.Close()
	s = open(t, dir)
	checkCounts(t, s, r, 20)
	waitCounted(t, s)
	checkTotals(t, s)
	checkCounts(t, s, r, 30)
}

// Deleting the host with the newest lines frees their IDs. Lines that reuse
// them still have to be counted.
func TestTotalsReusedIDs(t *testing.T) {
	s := open(t, t.TempDir())
	ingest := func(host string, n int) {
		t.Helper()
		p := model.LogPayload{Host: host}
		for range n {
			p.Lines = append(p.Lines, model.LogLine{Ts: ms(noon), Message: "hello"})
		}
		if _, err := s.Ingest(p, noon); err != nil {
			t.Fatal(err)
		}
	}
	d := must(s.getDay(ms(noon)/dayMs, true))
	d.counted.Store(false)
	ingest("web-1", 10)
	ingest("web-2", 90)
	must(s.countBatch(50))
	if err := s.DeleteHost("web-2"); err != nil {
		t.Fatal(err)
	}
	ingest("web-1", 5)
	for must(s.countBatch(50)) {
	}
	checkTotals(t, s)
	if n := must(s.Count(Query{From: 0, To: ms(noon) + 1})); n != 15 {
		t.Errorf("counted %d lines, want 15", n)
	}
}
