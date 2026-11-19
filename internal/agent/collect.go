package agent

import (
	"bufio"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// Collector reads host metrics from procfs. Root is the host's filesystem
// root: "/" on a plain server, or something like "/host" when the agent runs
// in a container with the host's / mounted read-only.
type Collector struct {
	Root string

	prevTime time.Time
	prevCPU  cpuTimes
	hasCPU   bool
	prevDisk map[string]diskCounters
	prevNet  map[string]netCounters
	plat     platformState // Windows collectors' state; empty elsewhere
}

func NewCollector(root string) *Collector {
	if root == "" {
		root = "/"
	}
	return &Collector{
		Root:     root,
		prevDisk: map[string]diskCounters{},
		prevNet:  map[string]netCounters{},
	}
}

func (c *Collector) path(p ...string) string {
	return filepath.Join(append([]string{c.Root}, p...)...)
}

// procPID1 returns a path inside /proc/1 when we're looking at a mounted host
// root, so mounts and network devices come from the host's namespaces rather
// than the container's. On a plain server /proc/self is what we want.
func (c *Collector) procPID1(p string) string {
	if c.Root == "/" {
		return c.path("proc", "self", p)
	}
	return c.path("proc", "1", p)
}

// Collect samples everything once. Rate metrics (disk and network
// throughput) need two samples, so the first call returns gauges only.
func (c *Collector) Collect(now time.Time) []model.Point {
	ts := now.Unix()
	var pts []model.Point
	add := func(metric string, v float64, tags map[string]string) {
		pts = append(pts, model.Point{Metric: metric, Ts: ts, Value: round(v), Tags: tags})
	}

	dt := now.Sub(c.prevTime).Seconds()
	haveRate := !c.prevTime.IsZero() && dt > 0
	c.prevTime = now

	if cpu, err := readCPU(c.path("proc", "stat")); err == nil {
		if c.hasCPU {
			d := cpu.sub(c.prevCPU)
			if total := d.total(); total > 0 {
				add("cpu.usage_pct", 100*(total-d.idle-d.iowait)/total, nil)
				add("cpu.user_pct", 100*(d.user+d.nice)/total, nil)
				add("cpu.system_pct", 100*(d.system+d.irq+d.softirq)/total, nil)
				add("cpu.iowait_pct", 100*d.iowait/total, nil)
				add("cpu.steal_pct", 100*d.steal/total, nil)
			}
		}
		c.prevCPU, c.hasCPU = cpu, true
	}

	if l, err := readLoad(c.path("proc", "loadavg")); err == nil {
		add("load.1", l.one, nil)
		add("load.5", l.five, nil)
		add("load.15", l.fifteen, nil)
		add("procs.running", l.running, nil)
		add("procs.total", l.total, nil)
	}

	if m, err := readMeminfo(c.path("proc", "meminfo")); err == nil && m["MemTotal"] > 0 {
		total, avail := m["MemTotal"], m["MemAvailable"]
		add("mem.total_bytes", total, nil)
		add("mem.available_bytes", avail, nil)
		add("mem.used_bytes", total-avail, nil)
		add("mem.used_pct", 100*(total-avail)/total, nil)
		if st := m["SwapTotal"]; st > 0 {
			used := st - m["SwapFree"]
			add("swap.used_bytes", used, nil)
			add("swap.used_pct", 100*used/st, nil)
		}
	}

	if mounts, err := readMounts(c.procPID1("mounts")); err == nil {
		for _, mt := range mounts {
			u, err := statfs(c.path(mt.point))
			if err != nil || u.total == 0 {
				continue
			}
			tags := map[string]string{"mount": mt.point, "device": mt.device}
			add("disk.total_bytes", u.total, tags)
			add("disk.used_bytes", u.used, tags)
			add("disk.used_pct", 100*u.used/(u.used+u.avail), tags)
			if u.inodes > 0 {
				add("disk.inodes_used_pct", 100*u.inodesUsed/u.inodes, tags)
			}
		}
	}

	if disks, err := readDiskstats(c.path("proc", "diskstats"), c.path("sys", "block")); err == nil {
		for name, cur := range disks {
			if prev, ok := c.prevDisk[name]; ok && haveRate && cur.read >= prev.read && cur.written >= prev.written {
				tags := map[string]string{"device": name}
				add("diskio.read_bytes_per_s", (cur.read-prev.read)/dt, tags)
				add("diskio.write_bytes_per_s", (cur.written-prev.written)/dt, tags)
			}
		}
		c.prevDisk = disks
	}

	if nics, err := readNetDev(c.procPID1("net/dev")); err == nil {
		for name, cur := range nics {
			if prev, ok := c.prevNet[name]; ok && haveRate && cur.rx >= prev.rx && cur.tx >= prev.tx {
				tags := map[string]string{"iface": name}
				add("net.rx_bytes_per_s", (cur.rx-prev.rx)/dt, tags)
				add("net.tx_bytes_per_s", (cur.tx-prev.tx)/dt, tags)
			}
		}
		c.prevNet = nics
	}

	// A mounted host root means the machine is a Linux host seen from a
	// container, so the native Windows collectors don't apply.
	if c.Root == "/" {
		c.platformCollect(add, dt, haveRate)
	}
	return pts
}

// Meta describes the host. It's cheap, so the agent sends it with every batch.
func (c *Collector) Meta(version string) *model.HostMeta {
	m := &model.HostMeta{Arch: runtime.GOARCH, AgentVersion: version, OS: runtime.GOOS}
	if b, err := os.ReadFile(c.path("proc", "sys", "kernel", "osrelease")); err == nil {
		m.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile(c.path("proc", "uptime")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			up, _ := strconv.ParseFloat(f[0], 64)
			m.UptimeSeconds = int64(up)
		}
	}
	if b, err := os.ReadFile(c.path("etc", "os-release")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
				m.OS = strings.Trim(v, `"`)
			}
		}
	}
	if cpu, err := os.ReadFile(c.path("proc", "stat")); err == nil {
		for _, line := range strings.Split(string(cpu), "\n") {
			if strings.HasPrefix(line, "cpu") && len(line) > 3 && line[3] >= '0' && line[3] <= '9' {
				m.CPUs++
			}
		}
	}
	if c.Root == "/" {
		platformMeta(m)
	}
	return m
}

// Hostname picks the host's name, preferring the mounted host root's
// /etc/hostname so a containerised agent reports the node, not the pod.
func (c *Collector) Hostname() string {
	if c.Root != "/" {
		if b, err := os.ReadFile(c.path("etc", "hostname")); err == nil {
			if h := strings.TrimSpace(string(b)); h != "" {
				return h
			}
		}
	}
	h, _ := os.Hostname()
	return h
}

func round(v float64) float64 {
	// Two decimals is plenty for dashboards and keeps payloads small.
	return math.Round(v*100) / 100
}

type cpuTimes struct {
	user, nice, system, idle, iowait, irq, softirq, steal float64
}

func (a cpuTimes) sub(b cpuTimes) cpuTimes {
	return cpuTimes{a.user - b.user, a.nice - b.nice, a.system - b.system, a.idle - b.idle,
		a.iowait - b.iowait, a.irq - b.irq, a.softirq - b.softirq, a.steal - b.steal}
}

func (a cpuTimes) total() float64 {
	return a.user + a.nice + a.system + a.idle + a.iowait + a.irq + a.softirq + a.steal
}

func readCPU(path string) (cpuTimes, error) {
	f, err := os.Open(path)
	if err != nil {
		return cpuTimes{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 9 || fields[0] != "cpu" {
			continue
		}
		var v [8]float64
		for i := range v {
			v[i], _ = strconv.ParseFloat(fields[i+1], 64)
		}
		return cpuTimes{v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]}, nil
	}
	return cpuTimes{}, os.ErrNotExist
}

type loadAvg struct{ one, five, fifteen, running, total float64 }

func readLoad(path string) (loadAvg, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return loadAvg{}, err
	}
	f := strings.Fields(string(b))
	if len(f) < 4 {
		return loadAvg{}, os.ErrInvalid
	}
	var l loadAvg
	l.one, _ = strconv.ParseFloat(f[0], 64)
	l.five, _ = strconv.ParseFloat(f[1], 64)
	l.fifteen, _ = strconv.ParseFloat(f[2], 64)
	if r, t, ok := strings.Cut(f[3], "/"); ok {
		l.running, _ = strconv.ParseFloat(r, 64)
		l.total, _ = strconv.ParseFloat(t, 64)
	}
	return l, nil
}

// readMeminfo returns /proc/meminfo values in bytes.
func readMeminfo(path string) (map[string]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]float64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		key, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		v, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		if len(fields) > 1 && fields[1] == "kB" {
			v *= 1024
		}
		out[key] = v
	}
	return out, sc.Err()
}

type mount struct{ device, point string }

// Filesystems that hold real data. Everything else (tmpfs, overlay, proc,
// cgroup, squashfs snaps, ...) is noise on a dashboard.
var realFS = map[string]bool{
	"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "zfs": true,
	"f2fs": true, "vfat": true, "exfat": true, "ntfs": true, "ntfs3": true, "bcachefs": true,
	"jfs": true, "reiserfs": true, "fuseblk": true, "nfs": true, "nfs4": true,
}

func readMounts(path string) ([]mount, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// btrfs subvolumes and bind mounts show one device many times. Keep the
	// shortest mount point per device so each disk is counted once.
	byDev := map[string]string{}
	var order []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 3 || !realFS[fields[2]] {
			continue
		}
		dev, point := fields[0], unescapeMount(fields[1])
		prev, seen := byDev[dev]
		if !seen {
			order = append(order, dev)
		}
		if !seen || len(point) < len(prev) {
			byDev[dev] = point
		}
	}
	out := make([]mount, 0, len(order))
	for _, dev := range order {
		out = append(out, mount{device: dev, point: byDev[dev]})
	}
	return out, sc.Err()
}

// unescapeMount decodes the octal escapes procfs uses for spaces and tabs
// in mount points ("/mnt/my\040disk").
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

type diskCounters struct{ read, written float64 }

// readDiskstats returns cumulative bytes read and written per whole disk.
// Partitions are dropped by keeping only names listed in /sys/block, and
// stacked devices by skipping any that have slaves.
func readDiskstats(path, sysBlock string) (map[string]diskCounters, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var whole map[string]bool
	if entries, err := os.ReadDir(sysBlock); err == nil {
		whole = map[string]bool{}
		for _, e := range entries {
			// Device-mapper and md devices (LUKS, LVM, RAID) sit on top of
			// physical disks; counting both would double every byte.
			if slaves, err := os.ReadDir(filepath.Join(sysBlock, e.Name(), "slaves")); err == nil && len(slaves) > 0 {
				continue
			}
			whole[e.Name()] = true
		}
	}
	out := map[string]diskCounters{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 10 {
			continue
		}
		name := fields[2]
		if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "zram") || strings.HasPrefix(name, "sr") {
			continue
		}
		if whole != nil && !whole[name] {
			continue
		}
		rd, _ := strconv.ParseFloat(fields[5], 64)
		wr, _ := strconv.ParseFloat(fields[9], 64)
		// diskstats always counts 512-byte sectors, whatever the device uses.
		out[name] = diskCounters{read: rd * 512, written: wr * 512}
	}
	return out, sc.Err()
}

type netCounters struct{ rx, tx float64 }

// Interfaces created by container runtimes and CNIs. Counting them would
// double every byte that also crosses the real NIC.
var virtualNIC = []string{"lo", "veth", "docker", "br-", "cni", "flannel", "cali", "lxc", "virbr", "vnet", "tun", "tap", "kube-", "cilium", "eni"}

func readNetDev(path string) (map[string]netCounters, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]netCounters{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if isVirtualNIC(name) {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) < 9 {
			continue
		}
		rx, _ := strconv.ParseFloat(fields[0], 64)
		tx, _ := strconv.ParseFloat(fields[8], 64)
		out[name] = netCounters{rx: rx, tx: tx}
	}
	return out, sc.Err()
}

func isVirtualNIC(name string) bool {
	for _, p := range virtualNIC {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

type diskUsage struct{ total, used, avail, inodes, inodesUsed float64 }
