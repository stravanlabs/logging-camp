package store

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stravanlabs/logging-camp/internal/model"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func pt(metric string, ts int64, v float64, tags ...string) model.Point {
	p := model.Point{Metric: metric, Ts: ts, Value: v}
	if len(tags) > 0 {
		p.Tags = map[string]string{}
		for i := 0; i+1 < len(tags); i += 2 {
			p.Tags[tags[i]] = tags[i+1]
		}
	}
	return p
}

func TestIngestQueryAndReload(t *testing.T) {
	s, path := openTemp(t)
	base := int64(1_699_999_800) // on a minute boundary, so buckets line up
	now := time.Unix(base+600, 0)

	var web1, web2 []model.Point
	for i := int64(0); i < 60; i++ {
		web1 = append(web1, pt("cpu.usage_pct", base+i*10, float64(i)))
		web2 = append(web2, pt("cpu.usage_pct", base+i*10, 100))
	}
	web1 = append(web1, pt("disk.used_pct", base, 40, "mount", "/"), pt("disk.used_pct", base, 90, "mount", "/data"))
	if n, err := s.Ingest(model.Payload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Points: web1}, now); err != nil || n != 62 {
		t.Fatalf("ingest web-1: n=%d err=%v", n, err)
	}
	if _, err := s.Ingest(model.Payload{Host: "web-2", Points: web2}, now); err != nil {
		t.Fatal(err)
	}

	// Bad points are skipped, not fatal.
	n, err := s.Ingest(model.Payload{Host: "web-1", Points: []model.Point{
		{Metric: "bad metric", Value: 1}, {Metric: "ok", Value: 1}, {Metric: "future", Ts: now.Unix() + 3600, Value: 1},
		{Metric: "ok", Value: 1, Tags: map[string]string{"bad key": "x"}},
		{Metric: "ok", Value: 2, Tags: map[string]string{"path": "/a,b=c <!channel>"}},
	}}, now)
	if err != nil || n != 2 {
		t.Fatalf("mixed batch: n=%d err=%v, want 2 accepted", n, err)
	}
	if lv := s.Latest(Filter{Metric: "ok", Tags: map[string]string{"path": "/a_b_c _!channel_"}}); len(lv) != 1 {
		t.Errorf("tag value should be sanitised, got %+v", s.Latest(Filter{Metric: "ok"}))
	}
	if _, err := s.Ingest(model.Payload{Host: "has space"}, now); err == nil {
		t.Error("want an error for an invalid host name")
	}

	// One-minute buckets over web-1: six raw points each.
	res, err := s.Query(Query{Filter: Filter{Metric: "cpu.usage_pct", Host: "web-1"}, From: base, To: now.Unix(), Step: 60})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || len(res[0].Points) != 10 {
		t.Fatalf("want 1 series with 10 buckets, got %+v", res)
	}
	if got := res[0].Points[0][1]; got != 2.5 { // avg of 0..5
		t.Errorf("first bucket avg = %v, want 2.5", got)
	}

	// Merging both hosts: max takes the worst host in every bucket.
	res, err = s.Query(Query{Filter: Filter{Metric: "cpu.usage_pct", Host: "web-*"}, From: base, To: now.Unix(), Step: 60, Agg: "max", By: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Points[0][1] != 100 {
		t.Errorf("merged max = %+v, want one series at 100", res)
	}

	// Group by tag.
	res, _ = s.Query(Query{Filter: Filter{Metric: "disk.used_pct"}, From: base - 60, To: now.Unix(), By: []string{"mount"}})
	if len(res) != 2 || res[0].Group["mount"] != "/" || res[1].Group["mount"] != "/data" {
		t.Errorf("group by mount = %+v", res)
	}

	if _, err := s.Query(Query{Filter: Filter{Metric: "cpu.usage_pct"}, Agg: "median"}); err == nil {
		t.Error("want an error for an unknown aggregation")
	}

	lv := s.Latest(Filter{Metric: "disk.used_pct", Tags: map[string]string{"mount": "/data"}})
	if len(lv) != 1 || lv[0].Value != 90 {
		t.Errorf("latest /data = %+v", lv)
	}

	// Reopening restores hosts, series and latest values from disk.
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if h, ok := s2.Host("web-1"); !ok || h.Tags["env"] != "prod" {
		t.Errorf("host after reopen = %+v, %v", h, ok)
	}
	lv = s2.Latest(Filter{Metric: "cpu.usage_pct", Host: "web-1"})
	if len(lv) != 1 || lv[0].Value != 59 {
		t.Errorf("latest after reopen = %+v, want 59", lv)
	}
	if got := len(s2.Metrics()); got != 3 {
		t.Errorf("metrics = %d, want 3 (cpu, disk, ok)", got)
	}
}

func TestPruneAndDelete(t *testing.T) {
	s, _ := openTemp(t)
	now := time.Unix(1_700_000_000, 0)
	s.Ingest(model.Payload{Host: "old", Points: []model.Point{pt("x", now.Unix()-1000, 1)}}, now.Add(-1000*time.Second))
	s.Ingest(model.Payload{Host: "new", Points: []model.Point{pt("x", now.Unix()-1000, 1), pt("x", now.Unix(), 2)}}, now)

	n, err := s.Prune(now.Unix() - 500)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("pruned %d points, want 2", n)
	}
	if _, ok := s.Host("old"); ok {
		t.Error("host silent since before the cutoff should be forgotten")
	}
	if _, ok := s.Host("new"); !ok {
		t.Error("active host should survive pruning")
	}

	if err := s.DeleteHost("new"); err != nil {
		t.Fatal(err)
	}
	if len(s.Hosts()) != 0 || len(s.Metrics()) != 0 {
		t.Errorf("after delete: hosts=%v metrics=%v", s.Hosts(), s.Metrics())
	}
}

func TestAutoStep(t *testing.T) {
	for _, c := range []struct{ span, want int64 }{{3600, 15}, {86400, 300}, {7 * 86400, 3600}} {
		if got := AutoStep(0, c.span); got != c.want {
			t.Errorf("AutoStep(%d) = %d, want %d", c.span, got, c.want)
		}
	}
}

func TestSeriesLimits(t *testing.T) {
	defer func(h, all int) { maxSeriesPerHost, maxSeries = h, all }(maxSeriesPerHost, maxSeries)
	maxSeriesPerHost, maxSeries = 3, 5
	s, path := openTemp(t)
	now := time.Unix(1_700_000_000, 0)
	points := func(prefix string, n int) []model.Point {
		var out []model.Point
		for i := range n {
			out = append(out, model.Point{Metric: "m", Value: 1, Tags: map[string]string{"id": fmt.Sprint(prefix, i)}})
		}
		return out
	}

	// A host gets 3 series; points for more are rejected.
	if n, err := s.Ingest(model.Payload{Host: "a", Points: points("x", 5)}, now); err != nil || n != 3 {
		t.Errorf("host a: accepted %d (err %v), want 3", n, err)
	}
	// Existing series keep working.
	if n, _ := s.Ingest(model.Payload{Host: "a", Points: points("x", 3)}, now.Add(time.Second)); n != 3 {
		t.Errorf("host a again: accepted %d, want 3", n)
	}
	// The store as a whole stops at 5.
	if n, _ := s.Ingest(model.Payload{Host: "b", Points: points("y", 3)}, now); n != 2 {
		t.Errorf("host b: accepted %d, want 2", n)
	}
	// The counts survive a restart, and deleting a host frees its share.
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, _ := s.Ingest(model.Payload{Host: "c", Points: points("z", 1)}, now); n != 0 {
		t.Errorf("after reload, store full: accepted %d, want 0", n)
	}
	if err := s.DeleteHost("a"); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.Ingest(model.Payload{Host: "c", Points: points("z", 3)}, now); n != 3 {
		t.Errorf("after deleting a: accepted %d, want 3", n)
	}
}

func TestHostLimit(t *testing.T) {
	s, path := openTemp(t)
	s.SetHostLimit(2)
	now := time.Unix(1_700_000_000, 0)
	agent := func(host string, at time.Time) error {
		_, err := s.Ingest(model.Payload{Host: host, Meta: &model.HostMeta{AgentVersion: "v1"}, Points: []model.Point{pt("m", 0, 1)}}, at)
		return err
	}
	want := func(what string, got, want error) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	// Names used by apps don't take a place.
	if _, err := s.Ingest(model.Payload{Host: "shop", Points: []model.Point{pt("m", 0, 1)}}, now); err != nil {
		t.Fatal(err)
	}
	want("first", agent("a", now), nil)
	want("second", agent("b", now), nil)
	want("third", agent("c", now), ErrHostLimit)
	if _, ok := s.Host("c"); ok {
		t.Error("a refused machine is listed")
	}
	if n := s.AgentHosts(now); n != 2 {
		t.Errorf("AgentHosts = %d, want 2", n)
	}
	want("a known machine", agent("a", now.Add(time.Minute)), nil)
	// An agent on a machine that only apps reported for is a new one.
	want("app's machine", agent("shop", now), ErrHostLimit)

	// b goes quiet and c takes its place. b is known, so it may come back.
	later := now.Add(2 * time.Hour)
	want("a later", agent("a", later), nil)
	want("replacement", agent("c", later), nil)
	want("b returns", agent("b", later), nil)
	want("fourth", agent("d", later), ErrHostLimit)

	// More machines than the limit keep working after a restart, as when a
	// license doesn't cover a new version. Removing them makes room.
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	s = s2
	s.SetHostLimit(2)
	for _, h := range []string{"a", "b", "c"} {
		want(h+" after restart", agent(h, later), nil)
	}
	want("d after restart", agent("d", later), ErrHostLimit)
	s.DeleteHost("b")
	s.DeleteHost("c")
	want("d after removals", agent("d", later), nil)

	s.SetHostLimit(0)
	want("no limit", agent("e", later), nil)
}
