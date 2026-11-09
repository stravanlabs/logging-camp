package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/store"
)

// maxSilence is the longest a rule can be muted. Anything longer should be
// a change to the rule.
const maxSilence = 30 * 24 * time.Hour

// handleAddSilence mutes a rule, on one host or all of them, for a while:
// {"rule": "High CPU", "host": "web-1", "for": "1h"}.
func (s *Server) handleAddSilence(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	var req struct {
		Rule string `json:"rule"`
		Host string `json:"host"`
		For  string `json:"for"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	d, err := time.ParseDuration(req.For)
	if err != nil || d <= 0 || d > maxSilence {
		writeError(w, http.StatusBadRequest, "for must be a duration like 1h, up to 720h")
		return
	}
	now := s.now().Unix()
	sl, err := s.store.AddSilence(store.Silence{Rule: req.Rule, Host: req.Host, Created: now, Until: now + int64(d.Seconds())})
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, sl)
}

func (s *Server) handleDeleteSilence(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.store.DeleteSilence(id)
	}
	if errors.Is(err, store.ErrNotFound) || id <= 0 {
		writeError(w, http.StatusNotFound, "no such silence")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleAlertHistory lists the alerts that fired in range=7d, newest
// first, along with any still firing.
func (s *Server) handleAlertHistory(w http.ResponseWriter, r *http.Request) {
	d := 7 * 24 * time.Hour
	if rng := r.URL.Query().Get("range"); rng != "" {
		var err error
		if d, err = time.ParseDuration(rng); err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "range must be a duration like 24h")
			return
		}
	}
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			return
		}
		limit = min(n, 1000)
	}
	list, err := s.store.Incidents(s.now().Add(-d).Unix(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"incidents": list})
}

// handleTestAlert sends a test message everywhere alerts go, and says how
// each one went.
func (s *Server) handleTestAlert(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": s.alerter.Test(r.Context(), s.now())})
}
