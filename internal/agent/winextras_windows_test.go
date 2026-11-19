package agent

import (
	"context"
	"log/slog"
	"testing"
	"time"
)

func TestWindowsExtraMetrics(t *testing.T) {
	t.Setenv("LOGGINGCAMP_WIN_SERVICES", "EventLog,NoSuchServiceXyz")
	c := NewCollector("")
	now := time.Now()
	c.Collect(now)
	time.Sleep(300 * time.Millisecond)
	got := map[string]float64{}
	svc := map[string]float64{}
	for _, p := range c.Collect(now.Add(time.Second)) {
		got[p.Metric] = p.Value
		if p.Metric == "service.running" {
			svc[p.Tags["service"]] = p.Value
		}
	}
	for _, m := range []string{"procs.total", "threads.total", "handles.total", "mem.commit_used_pct", "cpu.core_usage_pct"} {
		if got[m] <= 0 {
			t.Errorf("%s = %v, want a positive value", m, got[m])
		}
	}
	// These depend on the machine, so they're logged rather than required.
	for _, m := range []string{"diskio.read_bytes_per_s", "swap.used_pct"} {
		if _, ok := got[m]; !ok {
			t.Logf("no %s on this machine", m)
		}
	}
	if svc["EventLog"] != 1 {
		t.Errorf("service.running for EventLog = %v, want 1 (it always runs)", svc["EventLog"])
	}
	if _, ok := svc["NoSuchServiceXyz"]; ok {
		t.Error("a service that doesn't exist should report nothing, not 0")
	}
}

func TestWindowsEventLog(t *testing.T) {
	t.Setenv("LOGGINGCAMP_WIN_EVENTS", "Application")
	t.Setenv("LOGGINGCAMP_WIN_EVENT_LEVEL", "all")
	srcs := platformLogSources(Config{StateDir: t.TempDir()}, slog.New(slog.DiscardHandler))
	if len(srcs) != 1 {
		t.Fatalf("got %d sources, want 1", len(srcs))
	}
	w := srcs[0].(*winEvents)

	latest, err := latestRecordID("Application")
	if err != nil || latest == 0 {
		t.Skipf("can't read the Application log here: id=%d err=%v", latest, err)
	}
	// Pretend the agent last saw a few records ago, and read what followed.
	w.fetched["Application"] = latest - 5
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := w.fetch(ctx, "Application"); err != nil {
		t.Fatal(err)
	}
	lines := w.poll(100, 1<<20)
	if len(lines) == 0 {
		t.Fatal("no events came back")
	}
	for _, l := range lines {
		if l.Source == "" || l.Message == "" || l.Ts == 0 || l.Tags["channel"] != "Application" || l.Attrs["event_id"] == "" {
			t.Errorf("incomplete line: %+v", l)
		}
	}
	// The same lines come back until the server has them.
	if again := w.poll(100, 1<<20); len(again) != len(lines) {
		t.Errorf("poll after no commit returned %d lines, want the same %d", len(again), len(lines))
	}
	w.commit()
	if w.committed["Application"] != latest {
		t.Errorf("committed = %d, want %d", w.committed["Application"], latest)
	}
	if more := w.poll(100, 1<<20); len(more) != 0 {
		t.Errorf("got %d lines after commit, want none", len(more))
	}
}
