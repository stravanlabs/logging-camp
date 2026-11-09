package logstore

import (
	"encoding/json"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/logparse"
)

// A pattern's ID is a hash of its text, so when an upgrade changes the
// grouping rules (see logparse.PatternVersion), lines like the ones a
// saved search or pin picked get new IDs. PatternMoves finds the new IDs
// from the stored lines, and MovePatterns adds them to the search beside
// the old one, which still matches the older lines.

// maxMoves caps how many new patterns one old pattern can become in a
// search, keeping the ones with the most lines.
const maxMoves = 50

// PatternTerms lists the pattern IDs a search names: those it keeps
// (pattern:) and those it leaves out (-pattern:).
func PatternTerms(text string) (keep, drop []uint32) {
	for _, t := range splitTerms(text) {
		for _, v := range patternValues(t) {
			id, err := ParsePattern(v)
			switch {
			case err != nil:
			case t.negate:
				drop = append(drop, id)
			default:
				keep = append(keep, id)
			}
		}
	}
	return keep, drop
}

// patternValues reads the IDs in a pattern: term; nil for other terms.
func patternValues(t term) []string {
	m := fieldTerm.FindStringSubmatch(t.text)
	if t.phrase || m == nil || m[1] != "pattern" {
		return nil
	}
	return splitValues(m[2])
}

// MovePatterns adds to each pattern: term in a search the IDs its patterns
// moved to, and leaves the rest of the search as it was. Split reports a
// pattern that became several: new kinds of lines that would have joined
// it, such as a route not seen yet, match none of them.
func MovePatterns(text string, moves map[uint32][]uint32) (_ string, split bool) {
	rs := []rune(text)
	terms := splitTerms(text)
	for i := len(terms) - 1; i >= 0; i-- { // from the end, so earlier offsets hold
		t := terms[i]
		var ids []uint32
		for _, v := range patternValues(t) {
			id, err := ParsePattern(v)
			if err != nil {
				ids = nil // a term the search refuses anyway; leave it be
				break
			}
			ids = append(ids, id)
		}
		out := slices.Clone(ids)
		for _, id := range ids {
			split = split || len(moves[id]) > 1
			for _, to := range moves[id] {
				if !slices.Contains(out, to) {
					out = append(out, to)
				}
			}
		}
		if len(out) == len(ids) {
			continue
		}
		names := make([]string, len(out))
		for j, id := range out {
			names[j] = PatternName(id)
		}
		repl := "pattern:" + strings.Join(names, ",")
		if t.negate {
			repl = "-" + repl
		}
		rs = slices.Concat(rs[:t.at], []rune(repl), rs[t.end:])
	}
	return string(rs), split
}

// PatternMoves groups up to perID of each pattern's newest stored lines
// under the current rules, and returns the IDs they get now, most lines
// first. A pattern with no stored lines is left out.
func (s *Store) PatternMoves(ids []uint32, perID int) (map[uint32][]uint32, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	days := s.daysIn(0, 1<<62)
	out := map[uint32][]uint32{}
	for _, id := range ids {
		counts := map[uint32]int{}
		left := perID
		for _, d := range days {
			if left <= 0 {
				break
			}
			rows, err := d.db.Query(`SELECT message, attrs FROM lines WHERE pattern = ? ORDER BY ts DESC LIMIT ?`, id, left)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var msg, raw string
				if err := rows.Scan(&msg, &raw); err != nil {
					rows.Close()
					return nil, err
				}
				var attrs map[string]string
				if raw != "" {
					_ = json.Unmarshal([]byte(raw), &attrs)
				}
				counts[logparse.PatternID(logparse.Pattern(msg, attrs))]++
				left--
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return nil, err
			}
			rows.Close()
		}
		if len(counts) == 0 {
			continue
		}
		to := slices.Collect(maps.Keys(counts))
		sort.Slice(to, func(i, j int) bool {
			if counts[to[i]] != counts[to[j]] {
				return counts[to[i]] > counts[to[j]]
			}
			return to[i] < to[j]
		})
		out[id] = to[:min(len(to), maxMoves)]
	}
	return out, nil
}

// PatternSeen is a pattern's text and when its newest stored line was.
type PatternSeen struct {
	ID       string `json:"id"`
	Template string `json:"template"`
	Last     int64  `json:"last"` // ms
}

// PatternsSeen looks patterns up across every stored day. A pattern with
// no stored lines is left out.
func (s *Store) PatternsSeen(ids []uint32) (map[uint32]PatternSeen, error) {
	out := map[uint32]PatternSeen{}
	if len(ids) == 0 {
		return out, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, d := range s.daysIn(0, 1<<62) {
		rows, err := d.db.Query(`SELECT id, template, last FROM patterns WHERE id IN (` + joinNums(ids) + `)`)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id uint32
			var p PatternSeen
			if err := rows.Scan(&id, &p.Template, &p.Last); err != nil {
				rows.Close()
				return nil, err
			}
			if old, ok := out[id]; !ok || p.Last > old.Last {
				p.ID = PatternName(id)
				out[id] = p
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}
