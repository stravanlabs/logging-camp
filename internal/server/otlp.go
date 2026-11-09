package server

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/otlp"
	"github.com/stravan-labs/logging-camp/internal/store"
)

// handleOTLPMetrics accepts OpenTelemetry metric exports over HTTP, in
// protobuf or JSON. Counters arrive as rates and histograms as
// percentiles, ready to chart.
func (s *Server) handleOTLPMetrics(w http.ResponseWriter, r *http.Request) {
	raw, ok := otlpBody(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	payloads, err := s.metrics.DecodeMetrics(raw, ct, s.now())
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	for _, p := range payloads {
		if _, err := s.store.Ingest(p, s.now()); err != nil && !errors.Is(err, store.ErrInvalid) {
			s.log.Error("otlp metric ingest", "host", p.Host, "err", err)
			writeError(w, http.StatusServiceUnavailable, "could not store points")
			return
		}
	}
	otlpOK(w, ct)
}

// otlpBody reads a whole OTLP request body, answering the client itself
// when it can't.
func otlpBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	b, err := body(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return nil, false
	}
	defer b.Close()
	raw, err := io.ReadAll(b)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		return nil, false
	}
	return raw, true
}

// otlpOK sends an empty export response, which means full success.
func otlpOK(w http.ResponseWriter, contentType string) {
	if strings.Contains(contentType, "json") {
		writeJSON(w, http.StatusOK, struct{}{})
		return
	}
	w.Header().Set("Content-Type", "application/x-protobuf")
	w.WriteHeader(http.StatusOK)
}

// handleOTLPTraces accepts OpenTelemetry span exports over HTTP, in
// protobuf or JSON.
func (s *Server) handleOTLPTraces(w http.ResponseWriter, r *http.Request) {
	raw, ok := otlpBody(w, r)
	if !ok {
		return
	}
	ct := r.Header.Get("Content-Type")
	spans, err := otlp.DecodeTraces(raw, ct)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := s.traces.Ingest(spans, s.now()); err != nil {
		s.log.Error("otlp span ingest", "err", err)
		writeError(w, http.StatusServiceUnavailable, "could not store spans")
		return
	}
	s.noteVersions(spanVersions(spans))
	otlpOK(w, ct)
}
