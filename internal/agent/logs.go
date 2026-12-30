package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"github.com/stravanlabs/logging-camp/internal/model"
)

const (
	maxLogBatch      = 5000    // lines per request
	maxLogBatchBytes = 4 << 20 // message bytes per request
	scanEvery        = 10 * time.Second
)

// logShipper tails log sources and ships their entries to the server. It
// reads only as fast as the server accepts, so while the server is down
// the files and the journal hold the backlog, not agent memory.
type logShipper struct {
	cfg    Config
	host   string
	log    *slog.Logger
	client *http.Client

	specs   []fileSpec
	tails   map[string]*tail
	journal *journal
	redact  *logparse.Redactor // nil when masking is off
	state   *agentState
	scanned time.Time
	started bool
	warned  map[string]bool // paths already warned about, so each warns once

	mu     sync.Mutex
	counts []shipped
}

type fileSpec struct {
	glob string
	cri  bool
}

type shipped struct {
	at time.Time
	n  [len(levelNames)]int
}

// levelNames are the values of the level tag on logs.lines_per_min.
var levelNames = [...]string{logparse.Error, logparse.Warn, logparse.Info, logparse.Debug, "other"}

func levelIndex(lv string) int {
	for i, n := range levelNames[:4] {
		if n == lv {
			return i
		}
	}
	return len(levelNames) - 1
}

// newLogShipper works out which sources to read. It returns nil when there
// are none.
func newLogShipper(cfg Config, host string, client *http.Client, log *slog.Logger) *logShipper {
	root := cfg.Root
	if root == "" {
		root = "/"
	}
	s := &logShipper{cfg: cfg, host: host, log: log, client: client, tails: map[string]*tail{}}
	if mode(cfg.Redact) != "off" {
		s.redact = logparse.NewRedactor(cfg.RedactKeys)
	}
	for _, g := range cfg.Logs {
		if g = strings.TrimSpace(g); g != "" {
			s.specs = append(s.specs, fileSpec{glob: filepath.Join(root, g)})
		}
	}
	pods := filepath.Join(root, "var", "log", "pods")
	if mode(cfg.PodLogs) == "on" || (mode(cfg.PodLogs) == "auto" && isDir(pods)) {
		s.specs = append(s.specs, fileSpec{glob: filepath.Join(pods, "*", "*", "*.log"), cri: true})
	}

	var journalArgs []string
	useJournal := false
	if m := mode(cfg.Journal); m != "off" {
		_, err := exec.LookPath("journalctl")
		dir := filepath.Join(root, "var", "log", "journal")
		if root != "/" {
			journalArgs = []string{"--directory=" + dir}
		}
		useJournal = err == nil && (root == "/" || isDir(dir))
		if m == "on" && !useJournal {
			log.Warn("journal requested but journalctl or the journal directory is missing; skipping it")
		}
	}

	if len(s.specs) == 0 && !useJournal {
		return nil
	}
	s.state = loadState(cfg.StateDir, log)
	if useJournal {
		s.journal = newJournal(journalArgs, s.state.Journal, log)
	}
	return s
}

func mode(v string) string {
	switch v = strings.ToLower(strings.TrimSpace(v)); v {
	case "on", "true", "yes", "1":
		return "on"
	case "off", "false", "no", "0":
		return "off"
	}
	return "auto"
}

func isDir(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// describe summarises the sources for the startup log line.
func (s *logShipper) describe() []any {
	var files, pods int
	for _, sp := range s.specs {
		if sp.cri {
			pods++
		} else {
			files++
		}
	}
	return []any{"log_globs", files, "pod_logs", pods > 0, "journal", s.journal != nil, "redact", s.redact != nil, "state", s.state.path}
}

func (s *logShipper) run(ctx context.Context) {
	defer s.saveState(true)
	if s.journal != nil {
		go s.journal.run(ctx)
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var retryAt time.Time
	var backoff time.Duration
	failing := false
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if now.Before(retryAt) {
				continue
			}
			if now.Sub(s.scanned) >= scanEvery {
				s.scan(now)
			}
			// Keep going while there's a backlog, a few batches per tick.
			for range 10 {
				batch, polled, fromJournal := s.collect(now)
				if len(batch) == 0 {
					break
				}
				err := post(ctx, s.client, s.cfg, "/api/v1/logs", model.LogPayload{Host: s.host, Tags: s.cfg.Tags, Lines: batch})
				var rej *rejected
				if errors.As(err, &rej) {
					s.log.Error("server rejected log batch, dropping it", "lines", len(batch), "err", err)
					err = nil
				}
				if err != nil {
					if !failing {
						s.log.Warn("log send failed, will retry", "err", err)
					}
					failing = true
					backoff = min(max(2*backoff, 2*time.Second), time.Minute)
					retryAt = now.Add(backoff)
					break
				}
				if failing {
					s.log.Info("log shipping resumed")
				}
				failing, backoff = false, 0
				for _, t := range polled {
					t.commit()
				}
				if fromJournal {
					s.journal.commit()
				}
				s.count(now, batch)
				if len(batch) < maxLogBatch {
					break
				}
			}
			s.saveState(false)
		}
	}
}

// scan expands the globs and starts tailing new files.
func (s *logShipper) scan(now time.Time) {
	for _, sp := range s.specs {
		paths, _ := filepath.Glob(sp.glob)
		if len(paths) == 0 {
			s.checkFolder(sp.glob)
		}
		for _, p := range paths {
			if _, ok := s.tails[p]; ok || compressed(p) {
				continue
			}
			t := s.newTail(p, sp.cri)
			var err error
			if st, ok := s.state.Files[p]; ok {
				err = t.resume(st, now)
			} else {
				err = t.open(s.skipHistory(p), now)
			}
			switch {
			case err == nil:
				s.tails[p] = t
				delete(s.warned, p)
			case !errors.Is(err, errNotRegular) && !errors.Is(err, fs.ErrNotExist):
				s.warnOnce(p, "can't open a log file, so it isn't shipped", err)
			}
		}
	}
	s.started = true
	s.scanned = now
}

// checkFolder warns when the folder a glob looks in can't be opened.
// filepath.Glob skips such folders without an error, so a permission
// problem would otherwise look like a folder with no logs in it yet. A
// folder that doesn't exist stays quiet: its logs may simply not be
// written yet.
func (s *logShipper) checkFolder(glob string) {
	dir := filepath.Dir(glob)
	for strings.ContainsAny(dir, `*?[\`) {
		dir = filepath.Dir(dir)
	}
	f, err := os.Open(dir)
	if err == nil {
		f.Close()
		delete(s.warned, dir)
		return
	}
	if errors.Is(err, fs.ErrPermission) {
		s.warnOnce(dir, "can't open a log folder, so its files aren't shipped", err)
	}
}

// warnOnce logs a problem with a path the first time it's seen, so a file
// the agent may not read doesn't fill its log on every scan.
func (s *logShipper) warnOnce(path, msg string, err error) {
	if s.warned[path] {
		return
	}
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	s.warned[path] = true
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	s.log.Warn(msg, "path", s.hostPath(path), "err", err)
}

// skipHistory decides whether to start a newly found file at its end. On
// the very first run, existing files are history and are skipped. Files
// that appear later, or changed while the agent was stopped, are read
// from the top.
func (s *logShipper) skipHistory(path string) bool {
	if s.started {
		return false
	}
	if !s.state.loaded {
		return true
	}
	fi, err := os.Stat(path)
	return err != nil || !fi.ModTime().After(s.state.SavedAt)
}

// hostPath gives a path as the host sees it, without the mount prefix of
// an agent running in a container.
func (s *logShipper) hostPath(path string) string {
	if root := filepath.Clean(s.cfg.Root); root != "/" && root != "." {
		return "/" + strings.TrimPrefix(strings.TrimPrefix(path, root), "/")
	}
	return path
}

func (s *logShipper) newTail(path string, cri bool) *tail {
	t := &tail{path: path, cri: cri, source: s.hostPath(path)}
	if cri {
		// /var/log/pods/<namespace>_<pod>_<uid>/<container>/<restart>.log
		container := filepath.Base(filepath.Dir(path))
		parts := strings.SplitN(filepath.Base(filepath.Dir(filepath.Dir(path))), "_", 3)
		if len(parts) == 3 {
			t.source = parts[0] + "/" + container
			t.tags = map[string]string{"namespace": parts[0], "pod": parts[1], "container": container}
		}
	}
	return t
}

func compressed(p string) bool {
	switch filepath.Ext(p) {
	case ".gz", ".xz", ".bz2", ".zst", ".zip", ".lz4":
		return true
	}
	return false
}

// collect polls every source for one batch and says which sources to
// commit if it ships. Secrets are masked here, so they never leave the
// machine.
func (s *logShipper) collect(now time.Time) (batch []model.LogLine, polled []*tail, fromJournal bool) {
	defer func() {
		for i := range batch {
			batch[i].Message = s.redact.Apply(batch[i].Message, batch[i].Attrs)
		}
	}()
	per := max(200, maxLogBatch/max(1, len(s.tails)))
	size := 0
	for p, t := range s.tails {
		if len(batch) >= maxLogBatch || size >= maxLogBatchBytes {
			break
		}
		lines, gone := t.poll(now, min(per, maxLogBatch-len(batch)))
		if gone {
			t.close()
			delete(s.tails, p)
			delete(s.state.Files, p)
			s.state.dirty = true
			continue
		}
		if len(lines) > 0 {
			batch = append(batch, lines...)
			polled = append(polled, t)
			for _, l := range lines {
				size += len(l.Message)
			}
		}
	}
	if s.journal != nil && len(batch) < maxLogBatch && size < maxLogBatchBytes {
		if lines := s.journal.poll(maxLogBatch-len(batch), maxLogBatchBytes-size); len(lines) > 0 {
			batch = append(batch, lines...)
			fromJournal = true
		}
	}
	return batch, polled, fromJournal
}

// count remembers shipped lines for logs.lines_per_min. Backlog that ships
// late (after an outage, say) is left out, so it can't fake a spike.
func (s *logShipper) count(now time.Time, batch []model.LogLine) {
	sh := shipped{at: now}
	recent := now.Add(-2 * time.Minute).UnixMilli()
	for _, l := range batch {
		if l.Ts == 0 || l.Ts >= recent {
			sh.n[levelIndex(l.Level)]++
		}
	}
	s.mu.Lock()
	s.counts = append(s.counts, sh)
	s.mu.Unlock()
}

// points reports lines shipped over the last minute, per level.
func (s *logShipper) points(now time.Time) []model.Point {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	var sum [len(levelNames)]int
	keep := s.counts[:0]
	for _, c := range s.counts {
		if c.at.After(cutoff) {
			keep = append(keep, c)
			for i, n := range c.n {
				sum[i] += n
			}
		}
	}
	s.counts = keep
	pts := make([]model.Point, len(levelNames))
	for i, name := range levelNames {
		pts[i] = model.Point{Metric: "logs.lines_per_min", Ts: now.Unix(), Value: float64(sum[i]), Tags: map[string]string{"level": name}}
	}
	return pts
}

// agentState remembers how far each file and the journal have shipped,
// so a restart neither resends nor skips lines.
type agentState struct {
	Files   map[string]fileState `json:"files"`
	Journal string               `json:"journal_cursor,omitempty"`
	SavedAt time.Time            `json:"saved_at"`

	path   string
	loaded bool
	dirty  bool
	warned bool
}

type fileState struct {
	Ino    uint64 `json:"ino"`
	Offset int64  `json:"offset"`
	// Zone is the learned UTC offset, in seconds, of times the file writes
	// without a zone.
	Zone    int64 `json:"zone,omitempty"`
	ZoneSet bool  `json:"zone_set,omitempty"`
}

func loadState(dir string, log *slog.Logger) *agentState {
	st := &agentState{Files: map[string]fileState{}}
	if dir == "" {
		return st
	}
	st.path = filepath.Join(dir, "log-positions.json")
	raw, err := os.ReadFile(st.path)
	if err == nil && json.Unmarshal(raw, st) == nil {
		st.loaded = true
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Warn("can't read saved log positions", "err", err)
	}
	if st.Files == nil {
		st.Files = map[string]fileState{}
	}
	return st
}

// saveState writes positions at most every 5 seconds, or now when forced.
func (s *logShipper) saveState(force bool) {
	st := s.state
	for p, t := range s.tails {
		if t.f == nil {
			continue
		}
		if cur := t.state(); st.Files[p] != cur {
			st.Files[p] = cur
			st.dirty = true
		}
	}
	if s.journal != nil && s.journal.cursor != st.Journal {
		st.Journal = s.journal.cursor
		st.dirty = true
	}
	if !st.dirty || st.path == "" || (!force && time.Since(st.SavedAt) < 5*time.Second) {
		return
	}
	st.SavedAt = time.Now()
	raw, _ := json.Marshal(st)
	err := os.MkdirAll(filepath.Dir(st.path), 0o700)
	if err == nil {
		tmp := st.path + ".tmp"
		if err = os.WriteFile(tmp, raw, 0o600); err == nil {
			err = os.Rename(tmp, st.path)
		}
	}
	if err != nil {
		if !st.warned {
			s.log.Warn("can't save log positions, so a restart may skip or resend lines", "err", err)
			st.warned = true
		}
		return
	}
	st.dirty = false
}
