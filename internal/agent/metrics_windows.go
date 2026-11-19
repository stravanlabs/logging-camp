package agent

import (
	"fmt"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// More Windows metrics, beside the core ones in platform_windows.go:
//
//	diskio.read_bytes_per_s, diskio.write_bytes_per_s   per fixed drive
//	procs.total, threads.total, handles.total
//	mem.commit_used_bytes, mem.commit_limit_bytes, mem.commit_used_pct
//	swap.used_bytes, swap.used_pct                      the page file
//	cpu.core_usage_pct                                  per logical CPU
//	service.running                                     1 or 0 per watched service

var (
	psapi                        = syscall.NewLazyDLL("psapi.dll")
	procGetPerformanceInfo       = psapi.NewProc("GetPerformanceInfo")
	ntdll                        = syscall.NewLazyDLL("ntdll.dll")
	procNtQuerySystemInformation = ntdll.NewProc("NtQuerySystemInformation")
)

const (
	systemProcessorPerformanceInformation = 8
	systemPagefileInformation             = 18
	ioctlDiskPerformance                  = 0x70020
	statusInfoLengthMismatch              = 0xC0000004
)

// winExtras is what these collectors remember between samples.
type winExtras struct {
	prevDisk   map[string]diskCounters
	prevCores  []coreTimes
	warned     map[string]bool
	scm        windows.Handle
	pageWarned bool
}

type coreTimes struct{ busy, idle float64 }

// performanceInfo is PERFORMANCE_INFORMATION from psapi.h.
type performanceInfo struct {
	Size              uint32
	CommitTotal       uintptr
	CommitLimit       uintptr
	CommitPeak        uintptr
	PhysicalTotal     uintptr
	PhysicalAvailable uintptr
	SystemCache       uintptr
	KernelTotal       uintptr
	KernelPaged       uintptr
	KernelNonpaged    uintptr
	PageSize          uintptr
	HandleCount       uint32
	ProcessCount      uint32
	ThreadCount       uint32
}

func readPerformanceInfo() (performanceInfo, error) {
	pi := performanceInfo{Size: uint32(unsafe.Sizeof(performanceInfo{}))}
	r, _, err := procGetPerformanceInfo.Call(uintptr(unsafe.Pointer(&pi)), uintptr(pi.Size))
	if r == 0 {
		return pi, fmt.Errorf("GetPerformanceInfo: %w", err)
	}
	return pi, nil
}

// ntQuery calls NtQuerySystemInformation, growing the buffer as asked.
func ntQuery(class uint32, size int) ([]byte, error) {
	for range 6 {
		buf := make([]byte, size)
		var ret uint32
		status, _, _ := procNtQuerySystemInformation.Call(uintptr(class),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&ret)))
		switch {
		case status == 0:
			return buf[:ret], nil
		case status == statusInfoLengthMismatch:
			size = max(int(ret), size*2)
		default:
			return nil, fmt.Errorf("NtQuerySystemInformation(%d): status %#x", class, status)
		}
	}
	return nil, fmt.Errorf("NtQuerySystemInformation(%d): buffer kept growing", class)
}

// readPagefile returns the page file's total and used bytes, summed over all
// page files.
func readPagefile(pageSize uintptr) (total, used float64, err error) {
	buf, err := ntQuery(systemPagefileInformation, 4096)
	if err != nil {
		return 0, 0, err
	}
	// SYSTEM_PAGEFILE_INFORMATION: NextEntryOffset, TotalSize, TotalInUse and
	// PeakUsage as 32-bit counts of pages, then the file name.
	for off := 0; off+16 <= len(buf); {
		next := *(*uint32)(unsafe.Pointer(&buf[off]))
		total += float64(*(*uint32)(unsafe.Pointer(&buf[off+4]))) * float64(pageSize)
		used += float64(*(*uint32)(unsafe.Pointer(&buf[off+8]))) * float64(pageSize)
		if next == 0 {
			break
		}
		off += int(next)
	}
	return total, used, nil
}

// readCores returns busy and idle time for each logical CPU.
func readCores() ([]coreTimes, error) {
	// SYSTEM_PROCESSOR_PERFORMANCE_INFORMATION is 48 bytes per CPU: idle,
	// kernel, user, DPC and interrupt time, an interrupt count and padding.
	// Kernel time includes idle time.
	const entry = 48
	buf, err := ntQuery(systemProcessorPerformanceInformation, entry*runtime.NumCPU())
	if err != nil {
		return nil, err
	}
	out := make([]coreTimes, len(buf)/entry)
	for i := range out {
		p := buf[i*entry:]
		idle := float64(*(*int64)(unsafe.Pointer(&p[0])))
		kernel := float64(*(*int64)(unsafe.Pointer(&p[8])))
		user := float64(*(*int64)(unsafe.Pointer(&p[16])))
		out[i] = coreTimes{busy: kernel + user - idle, idle: idle}
	}
	return out, nil
}

// readDiskBytes returns the bytes read and written on a drive such as "C:\"
// since boot, from the disk performance counters the volume keeps. Opening a
// volume for this query needs no special rights.
func readDiskBytes(root string) (diskCounters, error) {
	h, err := windows.CreateFile(windows.StringToUTF16Ptr(`\\.\`+root[:2]), 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return diskCounters{}, err
	}
	defer windows.CloseHandle(h)
	// DISK_PERFORMANCE starts with BytesRead and BytesWritten as 64-bit counts.
	var buf [88]byte
	var ret uint32
	if err := windows.DeviceIoControl(h, ioctlDiskPerformance, nil, 0, &buf[0], uint32(len(buf)), &ret, nil); err != nil {
		return diskCounters{}, err
	}
	return diskCounters{
		read:    float64(*(*int64)(unsafe.Pointer(&buf[0]))),
		written: float64(*(*int64)(unsafe.Pointer(&buf[8]))),
	}, nil
}

// serviceRunning says whether a Windows service is running. Querying status
// needs only read access to the service manager, so no admin rights.
func (x *winExtras) serviceRunning(name string) (bool, error) {
	if x.scm == 0 {
		h, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
		if err != nil {
			return false, err
		}
		x.scm = h
	}
	s, err := windows.OpenService(x.scm, windows.StringToUTF16Ptr(name), windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return false, err
	}
	defer windows.CloseServiceHandle(s)
	var st windows.SERVICE_STATUS
	if err := windows.QueryServiceStatus(s, &st); err != nil {
		return false, err
	}
	return st.CurrentState == windows.SERVICE_RUNNING, nil
}

// collectExtras adds the metrics above to a sample.
func (c *Collector) collectExtras(add func(string, float64, map[string]string), dt float64, haveRate bool) {
	x := &c.plat.x
	if x.prevDisk == nil {
		x.prevDisk = map[string]diskCounters{}
		x.warned = map[string]bool{}
	}

	for _, root := range fixedDrives() {
		cur, err := readDiskBytes(root)
		if err != nil {
			continue
		}
		dev := root[:2]
		if prev, ok := x.prevDisk[dev]; ok && haveRate && cur.read >= prev.read && cur.written >= prev.written {
			tags := map[string]string{"device": dev}
			add("diskio.read_bytes_per_s", (cur.read-prev.read)/dt, tags)
			add("diskio.write_bytes_per_s", (cur.written-prev.written)/dt, tags)
		}
		x.prevDisk[dev] = cur
	}

	pageSize := uintptr(4096)
	if pi, err := readPerformanceInfo(); err == nil {
		if pi.PageSize > 0 {
			pageSize = pi.PageSize
		}
		add("procs.total", float64(pi.ProcessCount), nil)
		add("threads.total", float64(pi.ThreadCount), nil)
		add("handles.total", float64(pi.HandleCount), nil)
		if pi.CommitLimit > 0 {
			used, limit := float64(pi.CommitTotal*pageSize), float64(pi.CommitLimit*pageSize)
			add("mem.commit_used_bytes", used, nil)
			add("mem.commit_limit_bytes", limit, nil)
			add("mem.commit_used_pct", 100*used/limit, nil)
		}
	}

	if total, used, err := readPagefile(pageSize); err == nil && total > 0 {
		add("swap.used_bytes", used, nil)
		add("swap.used_pct", 100*used/total, nil)
	} else if err != nil && !x.pageWarned {
		x.pageWarned = true
	}

	if winEnabled("LOGGINGCAMP_WIN_PERCORE", true) {
		if cores, err := readCores(); err == nil {
			if len(x.prevCores) == len(cores) {
				for i, cur := range cores {
					db, di := cur.busy-x.prevCores[i].busy, cur.idle-x.prevCores[i].idle
					if total := db + di; total > 0 {
						add("cpu.core_usage_pct", 100*db/total, map[string]string{"core": strconv.Itoa(i)})
					}
				}
			}
			x.prevCores = cores
		}
	}

	for _, name := range winList("LOGGINGCAMP_WIN_SERVICES") {
		running, err := x.serviceRunning(name)
		if err != nil {
			// A service that doesn't exist reports nothing, rather than a 0
			// that would trip a "service down" alert on a typo.
			x.warned[name] = true
			continue
		}
		v := 0.0
		if running {
			v = 1
		}
		add("service.running", v, map[string]string{"service": name})
	}
}
