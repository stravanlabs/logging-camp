package server

import (
	"errors"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logstore"
	"github.com/stravan-labs/logging-camp/internal/store"
)

// Saved searches: named Logs page searches the whole team shares, each
// with an optional alert on how many lines match.

func (s *Server) handleSearches(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.SavedSearches()
	var rows []searchRow
	if err == nil {
		rows, err = s.searchRows(list)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"searches": rows, "slack": s.cfg.Alerts.SlackWebhook != ""})
}

func (s *Server) handleSaveSearch(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	var ss store.SavedSearch
	if !decodeJSON(w, r, &ss) {
		return
	}
	ss.ID = 0
	if raw := r.PathValue("id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id <= 0 {
			writeError(w, http.StatusNotFound, "no such saved search")
			return
		}
		ss.ID = id
	}
	if msg := s.checkSearch(&ss); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	saved, err := s.store.SaveSearch(ss, s.now())
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "no such saved search")
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
	case ss.ID == 0:
		writeJSON(w, http.StatusCreated, saved)
	default:
		writeJSON(w, http.StatusOK, saved)
	}
}

func (s *Server) handleDeleteSearch(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.store.DeleteSearch(id)
	}
	if errors.Is(err, store.ErrNotFound) || id <= 0 {
		writeError(w, http.StatusNotFound, "no such saved search")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkSearch tidies a saved search and says what's wrong with it, if
// anything.
func (s *Server) checkSearch(ss *store.SavedSearch) string {
	ss.Name = strings.TrimSpace(ss.Name)
	ss.Query = strings.TrimSpace(ss.Query)
	if ss.Name == "" || len(ss.Name) > 100 {
		return "name is required, up to 100 characters"
	}
	if ss.View != "" && ss.View != "patterns" {
		return "view must be patterns or empty"
	}
	var levels []string
	for _, l := range strings.Split(ss.Levels, ",") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if !slices.Contains(logstore.Levels, l) {
			return "level must be one of " + strings.Join(logstore.Levels, ", ")
		}
		levels = append(levels, l)
	}
	ss.Levels = strings.Join(levels, ",")
	ss.Host, ss.Source = strings.TrimSpace(ss.Host), strings.TrimSpace(ss.Source)
	if err := s.logs.Check(logstore.Query{Text: ss.Query, Host: ss.Host, Source: ss.Source}); err != nil {
		return strings.TrimPrefix(err.Error(), logstore.ErrInvalid.Error()+": ")
	}
	if a := ss.Alert; a != nil {
		if a.Op != ">" && a.Op != "<" {
			return "alert op must be > or <"
		}
		d, err := time.ParseDuration(a.Window)
		if err != nil || d < time.Minute || d > 24*time.Hour {
			return "alert window must be between 1m and 24h"
		}
		if a.Threshold < 0 || (a.Op == "<" && a.Threshold < 1) {
			return "alert threshold must be at least 0, or 1 for fewer than"
		}
		a.Window = shortDuration(d)
	}
	return ""
}

// jsonBody refuses writes that aren't JSON. Browsers can't send JSON to
// another site without asking first, so this stops other pages from
// changing saved searches behind a signed-in user's back.
func jsonBody(w http.ResponseWriter, r *http.Request) bool {
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send JSON with Content-Type: application/json")
		return false
	}
	return true
}
