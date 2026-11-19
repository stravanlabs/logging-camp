package agent

import (
	"testing"
	"time"
)

// A sample on Windows has to carry the same core metrics the Linux collector
// reads from procfs, or the dashboard shows an empty host.
func TestWindowsCollect(t *testing.T) {
	c := NewCollector("")
	now := time.Now()
	c.Collect(now) // the first sample only primes the rate counters
	time.Sleep(200 * time.Millisecond)
	got := map[string]float64{}
	for _, p := range c.Collect(now.Add(time.Second)) {
		got[p.Metric] = p.Value
	}
	for _, m := range []string{"cpu.usage_pct", "mem.total_bytes", "mem.used_pct", "disk.total_bytes", "disk.used_pct"} {
		if _, ok := got[m]; !ok {
			t.Errorf("no %s in a Windows sample", m)
		}
	}
	if p := got["mem.used_pct"]; p <= 0 || p > 100 {
		t.Errorf("mem.used_pct = %v, want 0-100", p)
	}
	if m := c.Meta("test"); m.CPUs == 0 || m.UptimeSeconds <= 0 || m.Kernel == "" {
		t.Errorf("Meta = %+v, want CPUs, uptime and kernel set", m)
	}
}
