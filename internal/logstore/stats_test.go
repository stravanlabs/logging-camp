package logstore

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

func TestStats(t *testing.T) {
	s := open(t, t.TempDir())
	var lines []model.LogLine
	// Two routes over two minutes: /orders takes 1..100ms, /users 200ms.
	for i := range 100 {
		at := noon.Add(-2*time.Minute + time.Duration(i)*time.Second)
		lines = append(lines, model.LogLine{Ts: ms(at),
			Message: fmt.Sprintf(`{"msg":"done","route":"/orders","duration_ms":%d}`, i+1)})
	}
	for i := range 10 {
		lines = append(lines, model.LogLine{Ts: ms(noon.Add(-time.Minute + time.Duration(i)*time.Second)), Level: "error",
			Message: `{"msg":"done","route":"/users","duration_ms":200}`})
	}
	lines = append(lines, model.LogLine{Ts: ms(noon.Add(-30 * time.Second)), Message: "no fields here"})
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	base := Query{From: ms(noon.Add(-2 * time.Minute)), To: ms(noon)}
	run := func(fn, field, by string, step time.Duration) StatResult {
		t.Helper()
		res, err := s.Stats(StatQuery{Query: base, Fn: fn, Field: field, By: by, Step: step.Milliseconds()}, 8)
		if err != nil {
			t.Fatalf("%s %s by %s: %v", fn, field, by, err)
		}
		return res
	}
	at := func(sr StatSeries, i int) float64 {
		if sr.Points[i] == nil {
			return math.NaN()
		}
		return *sr.Points[i]
	}

	// One bucket for the whole range: every duration together.
	all := run("p50", "duration_ms", "", 2*time.Minute)
	if len(all.Series) != 1 || all.Series[0].Lines != 110 {
		t.Fatalf("p50 = %+v", all)
	}
	if p := at(all.Series[0], 0); p < 52 || p > 58 { // 55 of 110, with 5% bins
		t.Errorf("p50 = %v", p)
	}
	if p := at(run("p99", "duration_ms", "", 2*time.Minute).Series[0], 0); p != 200 {
		t.Errorf("p99 = %v", p)
	}
	if a := at(run("avg", "duration_ms", "", 2*time.Minute).Series[0], 0); math.Abs(a-(5050+2000)/110.0) > 1e-9 {
		t.Errorf("avg = %v", a)
	}

	// Split by route, per minute: /orders is busiest, so it comes first.
	byRoute := run("max", "duration_ms", "route", time.Minute)
	if len(byRoute.Series) != 2 || byRoute.Series[0].Group != "/orders" || byRoute.Series[1].Group != "/users" {
		t.Fatalf("by route = %+v", byRoute.Series)
	}
	if o, u := byRoute.Series[0], byRoute.Series[1]; at(o, 0) != 60 || at(o, 1) != 100 || !math.IsNaN(at(u, 0)) || at(u, 1) != 200 {
		t.Errorf("max per minute: orders %v %v, users %v %v", at(o, 0), at(o, 1), at(u, 0), at(u, 1))
	}

	// Counting needs no field, and can split by level or a tag.
	byLevel := run("count", "", "level", 2*time.Minute)
	got := map[string]float64{}
	for _, sr := range byLevel.Series {
		got[sr.Group] = at(sr, 0)
	}
	if got["error"] != 10 || got["other"] != 101 || len(got) != 2 {
		t.Errorf("count by level = %v", got)
	}
	if env := run("count", "", "env", 2*time.Minute); len(env.Series) != 1 || env.Series[0].Group != "prod" || at(env.Series[0], 0) != 111 {
		t.Errorf("count by tag = %+v", env.Series)
	}

	// The search narrows what's charted, as everywhere else.
	q := base
	q.Text = "route:/users"
	res, err := s.Stats(StatQuery{Query: q, Fn: "sum", Field: "duration_ms", Step: 120_000}, 8)
	if err != nil || at(res.Series[0], 0) != 2000 {
		t.Errorf("sum with search = %+v, %v", res, err)
	}

	for _, bad := range []StatQuery{{Query: base, Fn: "median", Step: 60_000}, {Query: base, Fn: "avg", Step: 60_000}} {
		if _, err := s.Stats(bad, 8); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}
}
