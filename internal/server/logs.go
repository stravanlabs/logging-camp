package server

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logstore"
	"github.com/stravanlabs/logging-camp/internal/model"
	"github.com/stravanlabs/logging-camp/internal/otlp"
)

func (s *Server) handleLogIngest(w http.ResponseWriter, r *http.Request) {
	var p model.LogPayload
	if !decodeJSON(w, r, &p) {
		return
	}
	if !s.agentLogsAllowed(r, p.Host) {
		s.refuseHost(w, p.Host)
		return
	}
	n, err := s.logs.Ingest(p, s.now())
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		s.log.Error("log ingest", "host", p.Host, "err", err)
		writeError(w, http.StatusInternalServerError, "could not store log lines")
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"accepted": n, "rejected": len(p.Lines) - n})
}

// handleOTLPLogs accepts OpenTelemetry log exports over HTTP, in protobuf
// or JSON, so apps can point their OTLP log exporter straight at Logging Camp.
func (s *Server) handleOTLPLogs(w http.ResponseWriter, r *http.Request) {
	raw, ok := otlpBody(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	payloads, err := otlp.DecodeLogs(raw, ct)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, p := range payloads {
		if _, err := s.logs.Ingest(p, s.now()); err != nil && !errors.Is(err, logstore.ErrInvalid) {
			s.log.Error("otlp log ingest", "host", p.Host, "err", err)
			writeError(w, http.StatusServiceUnavailable, "could not store log lines")
			return
		}
	}
	s.noteVersions(logVersions(payloads))
	otlpOK(w, ct)
}

// logQuery reads the filters shared by the log endpoints: q (search text),
// host and source (globs), level (comma-separated), repeated tag=key:value,
// and range=1h or from/to in unix seconds. The default is the last hour.
func (s *Server) logQuery(r *http.Request) (logstore.Query, error) {
	v := r.URL.Query()
	q := logstore.Query{Host: v.Get("host"), Source: v.Get("source"), Text: v.Get("q")}
	q.To = s.now().UnixMilli() + 1
	q.From = q.To - time.Hour.Milliseconds()
	if rng := v.Get("range"); rng != "" {
		d, err := time.ParseDuration(rng)
		if err != nil || d <= 0 {
			return q, errors.New("range must be a duration like 1h or 15m")
		}
		q.From = q.To - d.Milliseconds()
	}
	for name, dst := range map[string]*int64{"from": &q.From, "to": &q.To} {
		if raw := v.Get(name); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return q, errors.New(name + " must be an integer (unix seconds)")
			}
			*dst = n * 1000
		}
	}
	if q.From >= q.To {
		return q, errors.New("from must be before to")
	}
	if lv := v.Get("level"); lv != "" {
		for _, l := range strings.Split(lv, ",") {
			if l = strings.TrimSpace(l); !slices.Contains(logstore.Levels, l) {
				return q, fmt.Errorf("level must be one of %s", strings.Join(logstore.Levels, ", "))
			}
			q.Levels = append(q.Levels, l)
		}
	}
	for _, t := range v["tag"] {
		k, val, ok := strings.Cut(t, ":")
		if !ok || k == "" {
			return q, errors.New("tag must look like key:value")
		}
		if q.Tags == nil {
			q.Tags = map[string]string{}
		}
		q.Tags[k] = val
	}
	return q, nil
}

func intParam(r *http.Request, name string, def int64) (int64, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, errors.New(name + " must be an integer")
	}
	return n, nil
}

// handleLogs returns lines newest first. "next" is a cursor for the page
// after this one (pass it back as before=). With after=<id> it returns
// lines that arrived since that id instead; "head" is the id to pass next
// time.
func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q, err := s.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err1 := intParam(r, "limit", 100)
	after, err2 := intParam(r, "after", 0)
	if err := errors.Join(err1, err2); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q.Limit = int(min(max(limit, 1), 1000))
	if before := r.URL.Query().Get("before"); before != "" {
		ts, id, ok := strings.Cut(before, ":")
		var e1, e2 error
		q.BeforeTs, e1 = strconv.ParseInt(ts, 10, 64)
		q.BeforeID, e2 = strconv.ParseInt(id, 10, 64)
		if !ok || e1 != nil || e2 != nil {
			writeError(w, http.StatusBadRequest, "before must be a cursor from a previous response")
			return
		}
	}
	head := s.logs.Head()
	if after > 0 {
		q.After, q.UpTo = after, head
	}
	lines, err := s.logs.Search(q)
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	var next any
	if after == 0 && len(lines) == q.Limit {
		last := lines[len(lines)-1]
		next = fmt.Sprintf("%d:%d", last.Ts, last.ID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines, "next": next, "head": head})
}

var histogramSteps = []int64{1, 2, 5, 10, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 10800, 21600, 43200, 86400}

// logStep is the "step" parameter in seconds, or else a round step that
// gives about 90 buckets across q's range.
func logStep(r *http.Request, q logstore.Query) (int64, error) {
	step, err := intParam(r, "step", 0)
	if err != nil || step > 0 {
		return step, err
	}
	want := (q.To - q.From) / 1000 / 90
	for _, st := range histogramSteps {
		if st >= want {
			return st, nil
		}
	}
	return histogramSteps[len(histogramSteps)-1], nil
}

// handleLogStats charts a number from matching lines, such as
// fn=p95&field=duration_ms&by=route, or counts them with fn=count. Each
// series has one point per bucket, null where it had no lines.
func (s *Server) handleLogStats(w http.ResponseWriter, r *http.Request) {
	q, err := s.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	step, err := logStep(r, q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	v := r.URL.Query()
	sq := logstore.StatQuery{Query: q, Fn: v.Get("fn"), Field: strings.TrimSpace(v.Get("field")), By: strings.TrimSpace(v.Get("by")), Step: step * 1000}
	if sq.Fn == "" {
		sq.Fn = "count"
	}
	res, err := s.logs.Stats(sq, 8)
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from": res.From / 1000, "to": q.To / 1000, "step": step, "fn": sq.Fn, "field": sq.Field, "by": sq.By,
		"groups": res.Groups, "series": res.Series,
	})
}

// handleLogHistogram counts matching lines per time bucket and level.
// Each bucket is [ts, count per level...] in the order of "levels".
func (s *Server) handleLogHistogram(w http.ResponseWriter, r *http.Request) {
	q, err := s.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	step, err := logStep(r, q)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	buckets, err := s.logs.Histogram(q, step*1000)
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	rows := make([][]int64, len(buckets))
	for i, b := range buckets {
		row := []int64{b.Ts / 1000}
		for _, c := range b.Counts {
			row = append(row, int64(c))
		}
		rows[i] = row
	}
	from := q.From - q.From%(step*1000)
	writeJSON(w, http.StatusOK, map[string]any{
		"from": from / 1000, "to": q.To / 1000, "step": step, "levels": logstore.Levels, "buckets": rows,
	})
}

// handleLogPatterns groups matching lines by pattern, most common first.
func (s *Server) handleLogPatterns(w http.ResponseWriter, r *http.Request) {
	q, err := s.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	limit, err := intParam(r, "limit", 50)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.logs.Patterns(q, int(limit), 30)
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// handleLogValues lists the most common values of one field or tag among
// recent lines matching the other filters, for search suggestions.
func (s *Server) handleLogValues(w http.ResponseWriter, r *http.Request) {
	q, err := s.logQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	key := r.URL.Query().Get("key")
	if key == "" {
		writeError(w, http.StatusBadRequest, "key is required")
		return
	}
	limit, err := intParam(r, "limit", 30)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	values, err := s.logs.Values(q, key, int(limit))
	if errors.Is(err, logstore.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "values": values})
}

// handleLogContext returns the lines around one line from the same stream.
func (s *Server) handleLogContext(w http.ResponseWriter, r *http.Request) {
	id, err1 := intParam(r, "id", 0)
	n, err2 := intParam(r, "n", 20)
	if err := errors.Join(err1, err2); err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}
	lines, err := s.logs.Context(id, int(n))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if lines == nil {
		writeError(w, http.StatusNotFound, "no such line; it may have aged out")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": lines})
}

// handleLogFacets lists hosts and sources that have lines in the range
// (24 hours by default), plus how much disk the logs use.
func (s *Server) handleLogFacets(w http.ResponseWriter, r *http.Request) {
	to := s.now().UnixMilli() + 1
	from := to - 24*time.Hour.Milliseconds()
	if rng := r.URL.Query().Get("range"); rng != "" {
		d, err := time.ParseDuration(rng)
		if err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "range must be a duration like 24h")
			return
		}
		from = to - d.Milliseconds()
	}
	f := s.logs.Facets(from, to)
	writeJSON(w, http.StatusOK, map[string]any{
		"hosts": f.Hosts, "sources": f.Sources, "tags": f.Tags, "fields": f.Fields, "bytes": f.Bytes, "days": f.Days,
		"retention": s.cfg.Logs.Retention.String(), "max_bytes": s.cfg.Logs.MaxBytes,
	})
}
