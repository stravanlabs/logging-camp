package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// A SavedSearch is a Logs page search kept under a name, so anyone on the
// team can come back to it. With an Alert, the server counts its matching
// lines on every alert pass and notifies when the count crosses the line.
type SavedSearch struct {
	ID      int64        `json:"id"`
	Name    string       `json:"name"`
	Query   string       `json:"q"`
	Host    string       `json:"host,omitempty"`
	Source  string       `json:"source,omitempty"`
	Levels  string       `json:"level,omitempty"` // comma-separated
	View    string       `json:"view,omitempty"`  // "patterns", or empty for lines
	Alert   *SearchAlert `json:"alert,omitempty"`
	Created int64        `json:"created"`
	// Split is when an upgrade split the search's pattern into several,
	// unix seconds; 0 if none did. Saving the search again clears it.
	Split int64 `json:"split,omitempty"`
}

// SearchAlert fires when a saved search matches more (or fewer) lines than
// Threshold within Window.
type SearchAlert struct {
	Op        string  `json:"op"` // ">" for more than, "<" for fewer than
	Threshold float64 `json:"threshold"`
	Window    string  `json:"window"` // a duration such as 5m
}

// WindowDuration is the alert's window; 5 minutes when it can't be read.
func (a SearchAlert) WindowDuration() time.Duration {
	if d, err := time.ParseDuration(a.Window); err == nil && d > 0 {
		return d
	}
	return 5 * time.Minute
}

var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("a saved search with that name already exists")
)

const savedCols = `id, name, query, host, source, levels, view, alert, created, split`

// SavedSearches lists saved searches by name.
func (s *Store) SavedSearches() ([]SavedSearch, error) {
	rows, err := s.db.Query(`SELECT ` + savedCols + ` FROM saved_searches ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SavedSearch{}
	for rows.Next() {
		ss, err := scanSaved(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ss)
	}
	return out, rows.Err()
}

func scanSaved(row interface{ Scan(...any) error }) (SavedSearch, error) {
	var ss SavedSearch
	var alert string
	if err := row.Scan(&ss.ID, &ss.Name, &ss.Query, &ss.Host, &ss.Source, &ss.Levels, &ss.View, &alert, &ss.Created, &ss.Split); err != nil {
		return ss, err
	}
	if alert != "" {
		ss.Alert = &SearchAlert{}
		if json.Unmarshal([]byte(alert), ss.Alert) != nil {
			ss.Alert = nil
		}
	}
	return ss, nil
}

// SaveSearch adds a saved search, or replaces the one with the same ID.
func (s *Store) SaveSearch(ss SavedSearch, now time.Time) (SavedSearch, error) {
	ss.Split = 0 // saved again, so someone has looked at it
	alert := ""
	if ss.Alert != nil {
		b, _ := json.Marshal(ss.Alert)
		alert = string(b)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var err error
	if ss.ID == 0 {
		ss.Created = now.Unix()
		var res sql.Result
		res, err = s.db.Exec(`INSERT INTO saved_searches (name, query, host, source, levels, view, alert, created) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			ss.Name, ss.Query, ss.Host, ss.Source, ss.Levels, ss.View, alert, ss.Created)
		if err == nil {
			ss.ID, _ = res.LastInsertId()
		}
	} else {
		var res sql.Result
		res, err = s.db.Exec(`UPDATE saved_searches SET name = ?, query = ?, host = ?, source = ?, levels = ?, view = ?, alert = ?, split = 0 WHERE id = ?`,
			ss.Name, ss.Query, ss.Host, ss.Source, ss.Levels, ss.View, alert, ss.ID)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return ss, ErrNotFound
			}
			err = s.db.QueryRow(`SELECT created FROM saved_searches WHERE id = ?`, ss.ID).Scan(&ss.Created)
		}
	}
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return ss, ErrDuplicate
	}
	return ss, err
}

// DeleteSearch removes a saved search.
func (s *Store) DeleteSearch(id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM saved_searches WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// RewriteSearches passes the search text of every saved search and pinned
// log chart through rewrite, keeps what changed, and says how many did.
// A saved search that rewrite says split is marked Split at now.
func (s *Store) RewriteSearches(rewrite func(string) (string, bool), now int64) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	type change struct {
		sql   string
		value any
		id    int64
	}
	var changes []change
	n := 0 // searches and pins changed
	rows, err := tx.Query(`SELECT id, query FROM saved_searches`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id int64
		var q string
		if err := rows.Scan(&id, &q); err != nil {
			rows.Close()
			return 0, err
		}
		to, split := rewrite(q)
		if to != q {
			changes = append(changes, change{`UPDATE saved_searches SET query = ? WHERE id = ?`, to, id})
		}
		if split {
			changes = append(changes, change{`UPDATE saved_searches SET split = ? WHERE id = ?`, now, id})
		}
		if to != q || split {
			n++
		}
	}
	rows.Close()
	rows, err = tx.Query(`SELECT id, params FROM pins WHERE kind IN ('logs', 'logstat')`)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return 0, err
		}
		var params map[string]string
		if json.Unmarshal([]byte(raw), &params) != nil || params["q"] == "" {
			continue
		}
		if to, _ := rewrite(params["q"]); to != params["q"] {
			params["q"] = to
			b, _ := json.Marshal(params)
			changes = append(changes, change{`UPDATE pins SET params = ? WHERE id = ?`, string(b), id})
			n++
		}
	}
	rows.Close()
	for _, c := range changes {
		if _, err := tx.Exec(c.sql, c.value, c.id); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}

// Meta reads a note the server keeps about itself; "" when there's none.
func (s *Store) Meta(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta records a note the server keeps about itself.
func (s *Store) SetMeta(key, value string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
