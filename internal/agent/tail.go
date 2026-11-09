package agent

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

const (
	// maxRead caps how much of one file a single poll reads.
	maxRead = 1 << 20
	// flushAfter is how long the last entry in a file waits for more
	// stack trace lines before it ships on its own.
	flushAfter = 2 * time.Second
)

var errNotRegular = errors.New("not a regular file")

// tail follows one log file through rotation and truncation and hands out
// whole entries. Nothing counts as shipped until commit, so when a send
// fails the next poll re-reads the same bytes instead of losing them.
type tail struct {
	path   string
	source string
	tags   map[string]string
	cri    bool // kubelet pod log format

	f         *os.File
	ino       uint64
	committed int64 // first byte not yet shipped
	pending   int64 // just past the last entry handed out
	size      int64
	grewAt    time.Time
	head      []byte // the file's first bytes, to notice it being rewritten

	// zone is the UTC offset of the times the file writes without a zone,
	// learned by comparing its newest line with when the file was written.
	// Until it's known, such times are read as local time.
	zone    time.Duration
	zoneSet bool
	seen    *time.Duration // the last offset observed, to learn only on agreement
}

const headLen = 64

// open opens the file at t.path. atEnd skips what's already in it.
func (t *tail) open(atEnd bool, now time.Time) error {
	f, err := os.Open(t.path)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return errNotRegular
	}
	t.f, t.ino, t.size, t.grewAt, t.head = f, inode(fi), fi.Size(), now, nil
	t.committed = 0
	if atEnd {
		t.committed = fi.Size()
	}
	t.pending = t.committed
	return nil
}

// resume opens the file at a saved offset, if the path still holds the
// same file. A different file appeared while the agent was stopped, so it
// is read from the top.
func (t *tail) resume(st fileState, now time.Time) error {
	if err := t.open(false, now); err != nil {
		return err
	}
	if st.Ino != 0 && st.Ino == t.ino && st.Offset <= t.size {
		t.committed, t.pending = st.Offset, st.Offset
	}
	t.zone, t.zoneSet = time.Duration(st.Zone)*time.Second, st.ZoneSet
	return nil
}

func (t *tail) close() {
	if t.f != nil {
		t.f.Close()
		t.f = nil
	}
}

func (t *tail) commit() { t.committed = t.pending }

func (t *tail) state() fileState {
	return fileState{Ino: t.ino, Offset: t.committed, Zone: int64(t.zone / time.Second), ZoneSet: t.zoneSet}
}

// poll returns entries that are ready, at most max of them (one more when
// the last one has to be finished). gone reports that the file was removed
// and everything in it has shipped, so the caller can drop this tail.
func (t *tail) poll(now time.Time, max int) (out []model.LogLine, gone bool) {
	if t.f == nil {
		if err := t.open(false, now); err != nil {
			return nil, errors.Is(err, os.ErrNotExist)
		}
	}
	fi, err := t.f.Stat()
	if err != nil {
		return nil, false
	}
	size := fi.Size()
	if t.rewritten(size) || size < t.committed {
		// Truncated in place (logrotate's copytruncate): start over.
		t.committed = 0
	}
	if size != t.size {
		t.size, t.grewAt = size, now
	}
	t.pending = t.committed
	if t.committed >= size {
		return nil, t.followRotation(now)
	}

	buf := make([]byte, min(size-t.committed, maxRead))
	n, _ := t.f.ReadAt(buf, t.committed)
	if n == 0 {
		return nil, false
	}
	buf = buf[:n]
	flush := t.committed+int64(n) >= size && now.Sub(t.grewAt) >= flushAfter
	entries, used := t.split(buf, flush, n == maxRead, max, now)
	t.pending = t.committed + int64(used)
	parsed := make([]logparse.Entry, len(entries))
	for i, e := range entries {
		parsed[i] = logparse.Analyze(e.b.String(), now)
	}
	if t.committed+int64(n) >= size && !t.cri {
		// The newest entry in the file, shipped or still held back, was
		// written when the file last changed.
		var newest logparse.Stamp
		if held := bytes.TrimSpace(buf[used:]); len(held) > 0 {
			first, _, _ := bytes.Cut(held, []byte("\n"))
			newest = logparse.Analyze(logparse.Sanitize(string(first)), now).Time
		} else if len(parsed) > 0 {
			newest = parsed[len(parsed)-1].Time
		}
		t.learnZone(newest, fi.ModTime())
	}
	out = make([]model.LogLine, len(entries))
	for i, e := range entries {
		out[i] = t.line(e, parsed[i], now)
	}
	return out, false
}

// learnZone works out which zone a file's zoneless times are in, from a
// line's written time and the moment the file was last modified. It rounds
// to 15 minutes, which every real zone offset is a multiple of. Gaps under
// an hour aren't zones (none is that close to UTC); they're slow writers
// or skewed clocks. It takes two readings in a row that agree.
func (t *tail) learnZone(st logparse.Stamp, written time.Time) {
	if st.IsZero() || st.Zoned {
		return
	}
	off := st.Time.Sub(written).Round(15 * time.Minute)
	if (off != 0 && off.Abs() < time.Hour) || off.Abs() > 14*time.Hour {
		return
	}
	if t.seen != nil && *t.seen == off {
		t.zone, t.zoneSet = off, true
	}
	t.seen = &off
}

// stamp turns a time read from a line into an instant. Zoneless times use
// the file's learned zone, then local time, then UTC: the first that isn't
// in the future. If all are, the time the line was read is used.
func (t *tail) stamp(st logparse.Stamp, read time.Time) time.Time {
	if st.Zoned {
		return st.Time
	}
	future := read.Add(5 * time.Minute)
	tries := []time.Time{st.In(time.Local), st.Time}
	if t.zoneSet {
		tries = append([]time.Time{st.Time.Add(-t.zone)}, tries...)
	}
	for _, ts := range tries {
		if !ts.After(future) {
			return ts
		}
	}
	return read
}

// rewritten reports whether the start of the file changed since the last
// poll. That catches a truncate that refilled the file past where we were.
func (t *tail) rewritten(size int64) bool {
	buf := make([]byte, min(headLen, size))
	n, _ := t.f.ReadAt(buf, 0)
	buf = buf[:n]
	same := bytes.HasPrefix(buf, t.head)
	t.head = buf
	return !same
}

// followRotation runs once the file is fully shipped and quiet. If the path
// now names a different file, it switches to it, reading from the top.
func (t *tail) followRotation(now time.Time) (gone bool) {
	if now.Sub(t.grewAt) < flushAfter {
		return false
	}
	fi, err := os.Stat(t.path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || t.ino == 0 || inode(fi) == t.ino {
		return false
	}
	t.close()
	if err := t.open(false, now); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	return false
}

type entry struct {
	ts   time.Time
	b    strings.Builder
	last string // the latest line, to tell whether the next one continues it
}

func (e *entry) add(line string) {
	e.last = line
	if e.b.Len() >= logparse.MaxMessage {
		return // Truncate marks it cut short
	}
	if e.b.Len() > 0 {
		e.b.WriteByte('\n')
	}
	e.b.WriteString(line)
}

// split turns buffered bytes into entries and reports how many bytes they
// cover. The last entry is held back, since its stack trace may still be
// arriving, unless flush says the file has gone quiet. full means buf is
// as large as a read gets; if one entry fills it, it ships anyway.
func (t *tail) split(buf []byte, flush, full bool, max int, now time.Time) ([]*entry, int) {
	var out []*entry
	var cur *entry
	used := 0
	finish := func(end int) {
		if cur != nil {
			out = append(out, cur)
			cur = nil
		}
		used = end
	}

	// A pod log splits long lines into partial records; join them first.
	var part strings.Builder
	partStart := -1
	var partTime time.Time

	pos := 0
	for pos < len(buf) && len(out) < max {
		start := pos
		var raw []byte
		if nl := bytes.IndexByte(buf[pos:], '\n'); nl >= 0 {
			raw, pos = buf[pos:pos+nl], pos+nl+1
		} else if flush {
			raw, pos = buf[pos:], len(buf)
		} else {
			break // a line still being written
		}
		text, ts := string(raw), now
		if t.cri {
			if c, ok := logparse.ParseCRI(strings.TrimSuffix(text, "\r")); ok {
				if partStart < 0 {
					partStart, partTime = start, c.Time
				}
				part.WriteString(c.Message)
				if c.Partial && part.Len() < logparse.MaxMessage {
					continue
				}
				text, ts, start = part.String(), partTime, partStart
				part.Reset()
				partStart = -1
			}
		}
		// Cut to size only after parsing, so a long JSON line still parses.
		text = logparse.Sanitize(text)
		if cur != nil && (text == "" || logparse.ContinuesAfter(cur.last, text)) {
			cur.add(text)
			continue
		}
		finish(start)
		if text == "" {
			used = pos
			continue
		}
		cur = &entry{ts: ts}
		cur.add(text)
	}
	if cur != nil && pos >= len(buf) && (flush || (full && len(out) == 0)) {
		end := pos
		if partStart >= 0 {
			end = partStart
		}
		finish(end)
	}
	if full && used == 0 && len(out) == 0 && cur == nil {
		// One line longer than a whole read: ship what we have, cut short.
		cur = &entry{ts: now}
		cur.add(logparse.Clean(string(buf)))
		finish(len(buf))
	}
	return out, used
}

// line builds what ships for an entry. Pod logs carry the runtime's own
// time; other files use the time written in the line when there is one,
// and otherwise when the agent read it.
func (t *tail) line(e *entry, en logparse.Entry, read time.Time) model.LogLine {
	ts := e.ts
	if !t.cri && !en.Time.IsZero() {
		ts = t.stamp(en.Time, read)
	}
	return model.LogLine{
		Ts:      ts.UnixMilli(),
		Source:  t.source,
		Level:   en.Level,
		Message: logparse.Truncate(en.Message),
		Tags:    t.tags,
		Attrs:   en.Attrs,
	}
}
