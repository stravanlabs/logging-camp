package agent

import (
	"fmt"
	"net"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// Windows has no /proc, so these read the same measurements from the Win32
// API. They fill in the metrics the Linux code reads from procfs, with the
// same names, so charts and alerts work the same way:
//
//	cpu.usage_pct, cpu.user_pct, cpu.system_pct
//	mem.total_bytes, mem.available_bytes, mem.used_bytes, mem.used_pct
//	disk.total_bytes, disk.used_bytes, disk.used_pct  (fixed drives)
//	net.rx_bytes_per_s, net.tx_bytes_per_s
//
// Not available here: load average, swap, inodes, disk throughput and the
// kernel's I/O wait and steal time.

var (
	kernel32            = syscall.NewLazyDLL("kernel32.dll")
	procGetSystemTimes  = kernel32.NewProc("GetSystemTimes")
	procGlobalMemStatus = kernel32.NewProc("GlobalMemoryStatusEx")
)

// platformState is what the Windows collectors remember between samples.
type platformState struct {
	prevCPU cpuTimes
	hasCPU  bool
	prevNet map[string]netCounters
	x       winExtras // the extra collectors, in metrics_windows.go
}

// filetimeTicks converts a FILETIME (100 ns units) to a number.
func filetimeTicks(f windows.Filetime) float64 {
	return float64(uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime))
}

// readSystemCPU returns cumulative CPU time. Windows counts idle time inside
// kernel time, so system time is kernel minus idle.
func readSystemCPU() (cpuTimes, error) {
	var idle, kernel, user windows.Filetime
	r, _, err := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user)))
	if r == 0 {
		return cpuTimes{}, fmt.Errorf("GetSystemTimes: %w", err)
	}
	i, k, u := filetimeTicks(idle), filetimeTicks(kernel), filetimeTicks(user)
	return cpuTimes{user: u, system: k - i, idle: i}, nil
}

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

func readMemory() (total, avail float64, err error) {
	m := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	r, _, e := procGlobalMemStatus.Call(uintptr(unsafe.Pointer(&m)))
	if r == 0 {
		return 0, 0, fmt.Errorf("GlobalMemoryStatusEx: %w", e)
	}
	return float64(m.TotalPhys), float64(m.AvailPhys), nil
}

// fixedDrives lists the local disks, such as "C:\".
func fixedDrives() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var out []string
	for i := 0; i < 26; i++ {
		if mask&(1<<uint(i)) == 0 {
			continue
		}
		root := string(rune('A'+i)) + `:\`
		p, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		if windows.GetDriveType(p) == windows.DRIVE_FIXED {
			out = append(out, root)
		}
	}
	return out
}

func driveUsage(root string) (diskUsage, error) {
	p, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return diskUsage{}, err
	}
	var avail, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &total, &free); err != nil {
		return diskUsage{}, err
	}
	return diskUsage{total: float64(total), used: float64(total - free), avail: float64(avail)}, nil
}

// readInterfaces returns cumulative bytes for each interface that is up,
// leaving out loopback and virtual adapters as the Linux code does.
func readInterfaces() map[string]netCounters {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	out := map[string]netCounters{}
	for _, in := range ifs {
		if in.Flags&net.FlagLoopback != 0 || in.Flags&net.FlagUp == 0 || isVirtualWindowsNIC(in.Name) {
			continue
		}
		row := windows.MibIfRow2{InterfaceIndex: uint32(in.Index)}
		if err := windows.GetIfEntry2Ex(windows.MibIfEntryNormal, &row); err != nil {
			continue
		}
		if row.OperStatus != windows.IfOperStatusUp {
			continue
		}
		out[in.Name] = netCounters{rx: float64(row.InOctets), tx: float64(row.OutOctets)}
	}
	return out
}

var virtualWindowsNICs = []string{"vEthernet", "Loopback", "isatap", "Teredo", "VMware", "VirtualBox", "Bluetooth", "Local Area Connection*"}

func isVirtualWindowsNIC(name string) bool {
	for _, p := range virtualWindowsNICs {
		if len(name) >= len(p) && name[:len(p)] == p {
			return true
		}
	}
	return false
}

// platformCollect adds this machine's metrics to a sample.
func (c *Collector) platformCollect(add func(string, float64, map[string]string), dt float64, haveRate bool) {
	st := &c.plat

	if cpu, err := readSystemCPU(); err == nil {
		if st.hasCPU {
			d := cpu.sub(st.prevCPU)
			if total := d.total(); total > 0 {
				add("cpu.usage_pct", 100*(total-d.idle)/total, nil)
				add("cpu.user_pct", 100*d.user/total, nil)
				add("cpu.system_pct", 100*d.system/total, nil)
			}
		}
		st.prevCPU, st.hasCPU = cpu, true
	}

	if total, avail, err := readMemory(); err == nil && total > 0 {
		add("mem.total_bytes", total, nil)
		add("mem.available_bytes", avail, nil)
		add("mem.used_bytes", total-avail, nil)
		add("mem.used_pct", 100*(total-avail)/total, nil)
	}

	for _, root := range fixedDrives() {
		u, err := driveUsage(root)
		if err != nil || u.total == 0 {
			continue
		}
		tags := map[string]string{"mount": root, "device": root[:2]}
		add("disk.total_bytes", u.total, tags)
		add("disk.used_bytes", u.used, tags)
		add("disk.used_pct", 100*u.used/u.total, tags)
	}

	if nics := readInterfaces(); nics != nil {
		for name, cur := range nics {
			if prev, ok := st.prevNet[name]; ok && haveRate && cur.rx >= prev.rx && cur.tx >= prev.tx {
				tags := map[string]string{"iface": name}
				add("net.rx_bytes_per_s", (cur.rx-prev.rx)/dt, tags)
				add("net.tx_bytes_per_s", (cur.tx-prev.tx)/dt, tags)
			}
		}
		st.prevNet = nics
	}

	c.collectExtras(add, dt, haveRate)
}

// platformMeta fills in what the host table shows for this machine.
func platformMeta(m *model.HostMeta) {
	v := windows.RtlGetVersion()
	m.Kernel = fmt.Sprintf("%d.%d.%d", v.MajorVersion, v.MinorVersion, v.BuildNumber)
	m.OS = "Windows " + m.Kernel
	m.UptimeSeconds = int64(windows.DurationSinceBoot().Seconds())
	m.CPUs = runtime.NumCPU()
}
