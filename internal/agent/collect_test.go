package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// fakeHost builds a host root the way the agent sees one inside a container.
func fakeHost(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("etc/hostname", "web-1\n")
	write("etc/os-release", "NAME=Debian\nPRETTY_NAME=\"Debian GNU/Linux 13\"\n")
	write("proc/sys/kernel/osrelease", "6.12.0\n")
	write("proc/uptime", "3600.50 7000.00\n")
	write("proc/loadavg", "0.50 0.75 1.00 3/412 999\n")
	write("proc/meminfo", "MemTotal: 1000 kB\nMemFree: 100 kB\nMemAvailable: 250 kB\nSwapTotal: 400 kB\nSwapFree: 300 kB\n")
	write("proc/stat", "cpu  100 0 50 800 50 0 0 0 0 0\ncpu0 50 0 25 400 25 0 0 0 0 0\ncpu1 50 0 25 400 25 0 0 0 0 0\n")
	// The test's own temp dir stands in for the host's root filesystem.
	write("proc/1/mounts", "/dev/sda1 / ext4 rw 0 0\n/dev/sda1 /var/lib/docker ext4 rw 0 0\ntmpfs /run tmpfs rw 0 0\n")
	write("proc/diskstats", "8 0 sda 10 0 1000 0 20 0 2000 0 0 0 0\n8 1 sda1 10 0 1000 0 20 0 2000 0 0 0 0\n253 0 dm-0 10 0 1000 0 20 0 2000 0 0 0 0\n")
	write("proc/1/net/dev", "Inter-|   Receive\n face |bytes packets errs drop fifo frame compressed multicast|bytes\n"+
		"    lo: 500 5 0 0 0 0 0 0 500 5 0 0 0 0 0 0\n"+
		"  eth0: 1000 10 0 0 0 0 0 0 2000 20 0 0 0 0 0 0\n"+
		"vethabc: 99 1 0 0 0 0 0 0 99 1 0 0 0 0 0 0\n")
	write("sys/block/sda/size", "1")
	write("sys/block/dm-0/slaves/sda", "")
	return root
}

func byMetric(pts []model.Point) map[string]model.Point {
	out := map[string]model.Point{}
	for _, p := range pts {
		out[p.Metric+"|"+model.FormatTags(p.Tags)] = p
	}
	return out
}

func TestCollect(t *testing.T) {
	root := fakeHost(t)
	c := NewCollector(root)
	if got := c.Hostname(); got != "web-1" {
		t.Errorf("hostname = %q, want web-1", got)
	}

	t0 := time.Unix(1_700_000_000, 0)
	first := byMetric(c.Collect(t0))
	if _, ok := first["cpu.usage_pct|"]; ok {
		t.Error("cpu usage needs two samples, got one on the first collect")
	}
	if got := first["mem.used_pct|"].Value; got != 75 {
		t.Errorf("mem.used_pct = %v, want 75", got)
	}
	if got := first["swap.used_pct|"].Value; got != 25 {
		t.Errorf("swap.used_pct = %v, want 25", got)
	}
	if got := first["load.5|"].Value; got != 0.75 {
		t.Errorf("load.5 = %v, want 0.75", got)
	}
	if _, ok := first["disk.used_pct|device=/dev/sda1,mount=/"]; !ok {
		t.Errorf("want disk usage for / once (bind mount and tmpfs dropped), got %v", keys(first))
	}

	// Advance the counters over 10 seconds: 100 busy jiffies out of 200
	// (20 of them I/O wait), 10 KB received, 20 KB sent and 200 KB written.
	os.WriteFile(filepath.Join(root, "proc/stat"), []byte("cpu  180 0 70 880 70 0 0 0 0 0\ncpu0 90 0 35 440 35 0 0 0 0 0\ncpu1 90 0 35 440 35 0 0 0 0 0\n"), 0o644)
	os.WriteFile(filepath.Join(root, "proc/1/net/dev"), []byte("  eth0: 11000 10 0 0 0 0 0 0 22000 20 0 0 0 0 0 0\n"), 0o644)
	os.WriteFile(filepath.Join(root, "proc/diskstats"), []byte("8 0 sda 10 0 1200 0 20 0 2400 0 0 0 0\n253 0 dm-0 10 0 1200 0 20 0 2400 0 0 0 0\n"), 0o644)

	second := byMetric(c.Collect(t0.Add(10 * time.Second)))
	if got := second["cpu.usage_pct|"].Value; got != 50 {
		t.Errorf("cpu.usage_pct = %v, want 50", got)
	}
	if got := second["cpu.iowait_pct|"].Value; got != 10 {
		t.Errorf("cpu.iowait_pct = %v, want 10", got)
	}
	if got := second["net.rx_bytes_per_s|iface=eth0"].Value; got != 1000 {
		t.Errorf("net rx = %v, want 1000", got)
	}
	if got := second["net.tx_bytes_per_s|iface=eth0"].Value; got != 2000 {
		t.Errorf("net tx = %v, want 2000", got)
	}
	if got := second["diskio.write_bytes_per_s|device=sda"].Value; got != 400*512/10 {
		t.Errorf("disk write = %v, want %v", got, 400*512/10)
	}
	for k := range second {
		if k == "diskio.read_bytes_per_s|device=dm-0" || k == "net.rx_bytes_per_s|iface=lo" || k == "net.rx_bytes_per_s|iface=vethabc" {
			t.Errorf("stacked or virtual device should be skipped: %s", k)
		}
	}

	m := c.Meta("test")
	if m.OS != "Debian GNU/Linux 13" || m.Kernel != "6.12.0" || m.CPUs != 2 || m.UptimeSeconds != 3600 {
		t.Errorf("meta = %+v", m)
	}
}

func TestUnescapeMount(t *testing.T) {
	if got := unescapeMount(`/mnt/my\040disk`); got != "/mnt/my disk" {
		t.Errorf("got %q", got)
	}
}

func keys(m map[string]model.Point) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}
