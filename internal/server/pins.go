package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/store"
)

func (s *Server) handlePins(w http.ResponseWriter, r *http.Request) {
	pins, err := s.store.Pins()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pins": pins})
}

// handleAddPin pins a chart to the Hosts page:
// {"title": "p95 latency by route", "kind": "logstat", "params": {"chart": "p95:duration_ms", "by": "route"}}.
func (s *Server) handleAddPin(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	var p store.Pin
	if !decodeJSON(w, r, &p) {
		return
	}
	p.ID, p.Created = 0, s.now().Unix()
	saved, added, err := s.store.AddPin(p)
	switch {
	case errors.Is(err, store.ErrInvalid):
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrInvalid.Error()+": "))
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case added:
		writeJSON(w, http.StatusCreated, saved)
	default:
		writeJSON(w, http.StatusOK, saved) // already pinned
	}
}

func (s *Server) handleDeletePin(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.store.DeletePin(id)
	}
	if errors.Is(err, store.ErrNotFound) || id <= 0 {
		writeError(w, http.StatusNotFound, "no such pin")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
