package server

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/logstore"
	"github.com/stravan-labs/logging-camp/internal/store"
)

// Saved searches and pins name log patterns by ID, and a pattern's ID
// comes from the grouping rules. When an upgrade changes the rules,
// movePatterns adds the new IDs to them on start, and marks a saved search
// whose pattern split into several, for someone to check. When a saved
// search's patterns get no lines for a day, the API says so (searchRows),
// since the app may have changed how it writes the line.

const patternVersionKey = "pattern_version"

// quietAfter is how long a saved search's patterns can go without a line
// before the UI points it out.
const quietAfter = 24 * time.Hour

// movePatterns moves saved searches and pins to the current grouping
// rules, once per change of rules.
func (s *Server) movePatterns() error {
	want := strconv.Itoa(logparse.PatternVersion)
	if v, err := s.store.Meta(patternVersionKey); err != nil || v == want {
		return err
	}
	var ids []uint32
	add := func(q string) {
		keep, drop := logstore.PatternTerms(q)
		for _, id := range append(keep, drop...) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	searches, err := s.store.SavedSearches()
	if err != nil {
		return err
	}
	for _, ss := range searches {
		add(ss.Query)
	}
	pins, err := s.store.Pins()
	if err != nil {
		return err
	}
	for _, p := range pins {
		add(p.Params["q"])
	}
	if len(ids) > 0 {
		moves, err := s.logs.PatternMoves(ids, 2000)
		if err != nil {
			return err
		}
		n, err := s.store.RewriteSearches(func(q string) (string, bool) { return logstore.MovePatterns(q, moves) }, s.now().Unix())
		if err != nil {
			return err
		}
		if n > 0 {
			s.log.Info("log patterns changed; moved saved searches and pins to the new ones", "changed", n)
		}
	}
	return s.store.SetMeta(patternVersionKey, want)
}

// searchRow is a saved search as the API shows it.
type searchRow struct {
	store.SavedSearch
	// Quiet is set when the patterns the search keeps have had no line
	// for a day.
	Quiet *quietPatterns `json:"quiet,omitempty"`
}

type quietPatterns struct {
	Last int64 `json:"last,omitempty"` // their newest line, ms; 0 when none is stored
}

func (s *Server) searchRows(list []store.SavedSearch) ([]searchRow, error) {
	keeps := make([][]uint32, len(list))
	var all []uint32
	for i, ss := range list {
		keeps[i], _ = logstore.PatternTerms(ss.Query)
		all = append(all, keeps[i]...)
	}
	seen, err := s.logs.PatternsSeen(all)
	if err != nil {
		return nil, err
	}
	cutoff := s.now().Add(-quietAfter).UnixMilli()
	rows := make([]searchRow, len(list))
	for i, ss := range list {
		rows[i].SavedSearch = ss
		if len(keeps[i]) == 0 {
			continue
		}
		var last int64
		for _, id := range keeps[i] {
			last = max(last, seen[id].Last)
		}
		if last < cutoff {
			rows[i].Quiet = &quietPatterns{Last: last}
		}
	}
	return rows, nil
}

// handlePatternsSeen looks up patterns by ID, such as 1a2b3c4d,5e6f7a8b,
// across every stored day: their text and their newest line.
func (s *Server) handlePatternsSeen(w http.ResponseWriter, r *http.Request) {
	var ids []uint32
	for _, v := range strings.Split(r.PathValue("ids"), ",") {
		id, err := logstore.ParsePattern(v)
		if err != nil || len(ids) == 100 {
			writeError(w, http.StatusBadRequest, "give up to 100 pattern IDs, such as 1a2b3c4d,5e6f7a8b")
			return
		}
		ids = append(ids, id)
	}
	seen, err := s.logs.PatternsSeen(ids)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []logstore.PatternSeen{}
	for _, id := range ids {
		if p, ok := seen[id]; ok && !slices.ContainsFunc(out, func(o logstore.PatternSeen) bool { return o.ID == p.ID }) {
			out = append(out, p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"patterns": out})
}
