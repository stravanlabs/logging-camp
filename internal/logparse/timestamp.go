package logparse

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Stamp is a time read from a log line. When the text names no time zone
// (Zoned is false), Time holds the wall clock as if it were UTC, and the
// reader decides which zone the file really uses.
type Stamp struct {
	Time  time.Time
	Zoned bool
}

func (s Stamp) IsZero() bool { return s.Time.IsZero() }

// In returns the instant a zoneless stamp means in loc. Zoned stamps are
// returned as they are.
func (s Stamp) In(loc *time.Location) time.Time {
	if s.Zoned {
		return s.Time
	}
	t := s.Time
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), loc)
}

var (
	// 2026-10-22T02:59:50.123Z, 2026-10-22 02:59:50,123 +0200 (Python),
	// 2026/10/22 02:59:50 (nginx errors, Go), optionally in brackets.
	isoStamp = regexp.MustCompile(`^\[?(\d{4})[-/](\d{2})[-/](\d{2})[T ](\d{2}):(\d{2}):(\d{2})(?:[.,](\d{1,9}))?(Z|[+-]\d{2}(?::?\d{2})?\b| [+-]\d{2}:?\d{2}\b| ?UTC\b| ?GMT\b)?`)
	// [22/Oct/2026:02:59:50 +0000] in access logs, a little way into the line.
	clfStamp = regexp.MustCompile(`\[(\d{2})/([A-Z][a-z]{2})/(\d{4}):(\d{2}):(\d{2}):(\d{2}) ([+-]\d{4})\]`)
	// Oct 22 02:59:50, classic syslog. No year.
	syslogStamp = regexp.MustCompile(`^([A-Z][a-z]{2}) +(\d{1,2}) (\d{2}):(\d{2}):(\d{2})\b`)
	// [Wed Oct 22 02:59:50.123456 2026], the Apache error log.
	apacheStamp = regexp.MustCompile(`^\[[A-Z][a-z]{2} ([A-Z][a-z]{2}) (\d{1,2}) (\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))? (\d{4})\]`)
	// I1022 02:59:50.123456, Kubernetes klog. No year.
	klogStamp = regexp.MustCompile(`^[IWEF](\d{2})(\d{2}) (\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,9}))?`)
)

var months = map[string]time.Month{
	"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
	"Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}

// LineTime finds when a line was written: a timestamp at its start, or an
// access log's bracketed time. now picks the year for formats without one.
func LineTime(line string, now time.Time) (Stamp, bool) {
	head := line[:min(len(line), 300)]
	if m := isoStamp.FindStringSubmatch(head); m != nil {
		return isoParts(m)
	}
	if m := clfStamp.FindStringSubmatch(head[:min(len(head), 200)]); m != nil {
		mon, ok := months[m[2]]
		if !ok {
			return Stamp{}, false
		}
		zone, ok := offsetZone(m[7])
		if !ok {
			return Stamp{}, false
		}
		t := time.Date(atoi(m[3]), mon, atoi(m[1]), atoi(m[4]), atoi(m[5]), atoi(m[6]), 0, zone)
		return Stamp{Time: t.UTC(), Zoned: true}, plausible(t)
	}
	if m := apacheStamp.FindStringSubmatch(head); m != nil {
		mon, ok := months[m[1]]
		if !ok {
			return Stamp{}, false
		}
		t := time.Date(atoi(m[7]), mon, atoi(m[2]), atoi(m[3]), atoi(m[4]), atoi(m[5]), nanos(m[6]), time.UTC)
		return Stamp{Time: t}, plausible(t)
	}
	if m := syslogStamp.FindStringSubmatch(head); m != nil {
		mon, ok := months[m[1]]
		if !ok {
			return Stamp{}, false
		}
		return yearless(now, mon, atoi(m[2]), atoi(m[3]), atoi(m[4]), atoi(m[5]), 0)
	}
	if m := klogStamp.FindStringSubmatch(head); m != nil {
		mon := atoi(m[1])
		if mon < 1 || mon > 12 {
			return Stamp{}, false
		}
		return yearless(now, time.Month(mon), atoi(m[2]), atoi(m[3]), atoi(m[4]), atoi(m[5]), nanos(m[6]))
	}
	return Stamp{}, false
}

func isoParts(m []string) (Stamp, bool) {
	mon := atoi(m[2])
	if mon < 1 || mon > 12 {
		return Stamp{}, false
	}
	t := time.Date(atoi(m[1]), time.Month(mon), atoi(m[3]), atoi(m[4]), atoi(m[5]), atoi(m[6]), nanos(m[7]), time.UTC)
	switch z := strings.TrimSpace(m[8]); z {
	case "":
		return Stamp{Time: t}, plausible(t)
	case "Z", "UTC", "GMT":
		return Stamp{Time: t, Zoned: true}, plausible(t)
	default:
		zone, ok := offsetZone(z)
		if !ok {
			return Stamp{}, false
		}
		t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), zone).UTC()
		return Stamp{Time: t, Zoned: true}, plausible(t)
	}
}

// yearless fills in the year for syslog and klog times: this year, unless
// that would put the line more than two days in the future (a December
// line read in January).
func yearless(now time.Time, mon time.Month, day, h, mi, s, ns int) (Stamp, bool) {
	t := time.Date(now.Year(), mon, day, h, mi, s, ns, time.UTC)
	if t.After(now.Add(48 * time.Hour)) {
		t = t.AddDate(-1, 0, 0)
	}
	return Stamp{Time: t}, true
}

// offsetZone reads +02, +0200 or +02:00.
func offsetZone(z string) (*time.Location, bool) {
	if len(z) < 3 || (z[0] != '+' && z[0] != '-') {
		return nil, false
	}
	digits := strings.ReplaceAll(z[1:], ":", "")
	h, m := atoi(digits[:2]), 0
	if len(digits) >= 4 {
		m = atoi(digits[2:4])
	}
	if h > 14 || m > 59 {
		return nil, false
	}
	secs := h*3600 + m*60
	if z[0] == '-' {
		secs = -secs
	}
	return time.FixedZone("", secs), true
}

// TimeValue reads a time from a structured field: an ISO 8601 string or a
// unix time in seconds, milliseconds, microseconds or nanoseconds.
func TimeValue(v string) (Stamp, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return Stamp{}, false
	}
	if m := isoStamp.FindStringSubmatch(v); m != nil && len(m[0]) >= len(v)-1 {
		return isoParts(m)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return Stamp{}, false
	}
	var t time.Time
	switch {
	case f < 1e11:
		t = time.Unix(0, int64(f*1e9))
	case f < 1e14:
		t = time.UnixMilli(int64(f))
	case f < 1e17:
		t = time.UnixMicro(int64(f))
	default:
		t = time.Unix(0, int64(f))
	}
	return Stamp{Time: t.UTC(), Zoned: true}, plausible(t)
}

// plausible rules out numbers that only look like times, such as a
// "time": 0.042 that is really a duration.
func plausible(t time.Time) bool { return t.Year() >= 2000 && t.Year() <= 2100 }

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// nanos reads a fraction of a second from its digits: "123" is 123ms.
func nanos(frac string) int {
	if frac == "" {
		return 0
	}
	frac = (frac + "000000000")[:9]
	return atoi(frac)
}
