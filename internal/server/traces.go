package server

import (
	"errors"
	"net/http"

	"github.com/stravan-labs/logging-camp/internal/tracestore"
)

// traceQuery reads q (the search) and the time range, the same way the
// log endpoints do.
func (s *Server) traceQuery(r *http.Request) (tracestore.Query, error) {
	lq, err := s.logQuery(r)
	if err != nil {
		return tracestore.Query{}, err
	}
	q := tracestore.Query{From: lq.From, To: lq.To, Text: lq.Text, Slowest: r.URL.Query().Get("sort") == "slowest"}
	return q, tracestore.Check(q)
}

// handleTraces lists requests, newest first or with sort=slowest.
func (s *Server) handleTraces(w http.ResponseWriter, r *http.Request) {
	q, err := s.traceQuery(r)
	limit, err2 := intParam(r, "limit", 100)
	if err := errors.Join(err, err2); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q.Limit = int(limit)
	rows, err := s.traces.Search(q)
	if err != nil {
		s.log.Error("trace search", "err", err)
		writeError(w, http.StatusInternalServerError, "trace search failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"traces": rows})
}

// handleTrace returns one trace's spans, oldest first.
func (s *Server) handleTrace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !tracestore.ValidTraceID(id) {
		writeError(w, http.StatusBadRequest, "a trace ID is 32 hex digits")
		return
	}
	spans, err := s.traces.Trace(id)
	if err != nil {
		s.log.Error("trace", "id", id, "err", err)
		writeError(w, http.StatusInternalServerError, "could not read the trace")
		return
	}
	if len(spans) == 0 {
		writeError(w, http.StatusNotFound, "no spans for this trace; it may be older than the retention")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"spans": spans})
}

// handleServices sums up each service's requests, errors and durations,
// with a trend of buckets steps (default 60).
func (s *Server) handleServices(w http.ResponseWriter, r *http.Request) {
	q, err := s.traceQuery(r)
	buckets, err2 := intParam(r, "buckets", 60)
	if err := errors.Join(err, err2); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	stats, err := s.traces.Services(q, int(buckets))
	if err != nil {
		s.log.Error("services", "err", err)
		writeError(w, http.StatusInternalServerError, "could not sum up services")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"services": stats, "from": q.From, "to": q.To})
}
