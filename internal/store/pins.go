package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A Pin is a chart pinned to the Hosts page: an Explore chart, a chart of
// log fields, or a search's log volume. Params are the URL parameters of
// the page it came from, so it draws the same chart and links back there.
type Pin struct {
	ID      int64             `json:"id"`
	Title   string            `json:"title"`
	Kind    string            `json:"kind"`
	Params  map[string]string `json:"params"`
	Created int64             `json:"created"`
}

// PinKinds are the charts that can be pinned: metric (Explore), logstat
// (a chart of log fields) and logs (log volume).
var PinKinds = []string{"metric", "logstat", "logs"}

// MaxPins keeps the Hosts page a page, not a wall.
const MaxPins = 24

var pinParam = regexp.MustCompile(`^[a-z_]{1,20}$`)

// AddPin pins a chart and returns it. Pinning the same chart again returns
// the pin it already has, with added false.
func (s *Store) AddPin(p Pin) (saved Pin, added bool, err error) {
	if p.Title = strings.TrimSpace(p.Title); p.Title == "" || len(p.Title) > 120 {
		return p, false, fmt.Errorf("%w: a pin needs a title of up to 120 characters", ErrInvalid)
	}
	if !slices.Contains(PinKinds, p.Kind) {
		return p, false, fmt.Errorf("%w: kind must be one of %s", ErrInvalid, strings.Join(PinKinds, ", "))
	}
	params := map[string]string{}
	for k, v := range p.Params {
		if !pinParam.MatchString(k) || len(v) > 1000 {
			return p, false, fmt.Errorf("%w: bad parameter %q", ErrInvalid, k)
		}
		if v != "" {
			params[k] = v
		}
	}
	if len(params) > 12 {
		return p, false, fmt.Errorf("%w: too many parameters", ErrInvalid)
	}
	p.Params = params
	raw, _ := json.Marshal(params) // keys sorted, so the same chart reads the same
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var n int
	switch err := s.db.QueryRow(`SELECT id, title, created FROM pins WHERE kind = ? AND params = ?`, p.Kind, string(raw)).Scan(&p.ID, &p.Title, &p.Created); {
	case err == nil:
		return p, false, nil
	case !errors.Is(err, sql.ErrNoRows):
		return p, false, err
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM pins`).Scan(&n); err != nil {
		return p, false, err
	}
	if n >= MaxPins {
		return p, false, fmt.Errorf("%w: up to %d charts can be pinned; unpin one first", ErrInvalid, MaxPins)
	}
	err = s.db.QueryRow(`INSERT INTO pins (title, kind, params, created) VALUES (?, ?, ?, ?) RETURNING id`,
		p.Title, p.Kind, string(raw), p.Created).Scan(&p.ID)
	return p, err == nil, err
}

// Pins lists pinned charts, oldest first.
func (s *Store) Pins() ([]Pin, error) {
	rows, err := s.db.Query(`SELECT id, title, kind, params, created FROM pins ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Pin{}
	for rows.Next() {
		var p Pin
		var params string
		if err := rows.Scan(&p.ID, &p.Title, &p.Kind, &params, &p.Created); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(params), &p.Params)
		out = append(out, p)
	}
	return out, rows.Err()
}

// DeletePin unpins a chart.
func (s *Store) DeletePin(id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM pins WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
