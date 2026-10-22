package store

import (
	"encoding/json"
	"fmt"
	"strings"
)

// A Silence mutes notifications for a rule, on one host or on all of them,
// until a time. The alert still shows on the Alerts page.
type Silence struct {
	ID      int64  `json:"id"`
	Rule    string `json:"rule"`
	Host    string `json:"host,omitempty"` // empty mutes the rule everywhere
	Until   int64  `json:"until"`          // unix seconds
	Created int64  `json:"created"`
}

// AddSilence stores a silence and returns it with its ID.
func (s *Store) AddSilence(sl Silence) (Silence, error) {
	if sl.Rule = strings.TrimSpace(sl.Rule); sl.Rule == "" || len(sl.Rule) > 200 {
		return sl, fmt.Errorf("%w: a silence needs the rule's name", ErrInvalid)
	}
	if sl.Until <= sl.Created {
		return sl, fmt.Errorf("%w: a silence must end in the future", ErrInvalid)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.db.QueryRow(`INSERT INTO silences (rule, host, until, created) VALUES (?, ?, ?, ?) RETURNING id`,
		sl.Rule, sl.Host, sl.Until, sl.Created).Scan(&sl.ID)
	return sl, err
}

// Silences lists the silences still in effect at now, ending soonest first.
func (s *Store) Silences(now int64) ([]Silence, error) {
	rows, err := s.db.Query(`SELECT id, rule, host, until, created FROM silences WHERE until > ? ORDER BY until, id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Silence{}
	for rows.Next() {
		var sl Silence
		if err := rows.Scan(&sl.ID, &sl.Rule, &sl.Host, &sl.Until, &sl.Created); err != nil {
			return nil, err
		}
		out = append(out, sl)
	}
	return out, rows.Err()
}

// DeleteSilence ends a silence early.
func (s *Store) DeleteSilence(id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM silences WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// An Incident is one stretch of an alert firing, kept for the history and
// so a restart doesn't page about alerts that were already sent.
type Incident struct {
	ID       int64           `json:"id"`
	Key      string          `json:"-"` // which series or search it fired on
	Rule     string          `json:"rule"`
	Host     string          `json:"host,omitempty"`
	Fired    int64           `json:"fired"`              // unix seconds
	Resolved int64           `json:"resolved,omitempty"` // 0 while firing
	Muted    bool            `json:"muted,omitempty"`    // nobody was told
	Detail   json.RawMessage `json:"detail"`             // the alert as it fired
}

const incidentCols = `id, key, rule, host, fired, resolved, muted, detail`

// OpenIncident records an alert that started firing and returns its ID.
func (s *Store) OpenIncident(in Incident) (int64, error) {
	if len(in.Detail) == 0 {
		in.Detail = json.RawMessage(`{}`)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	err := s.db.QueryRow(`INSERT INTO incidents (key, rule, host, fired, muted, detail) VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
		in.Key, in.Rule, in.Host, in.Fired, in.Muted, string(in.Detail)).Scan(&in.ID)
	return in.ID, err
}

// CloseIncident records when an alert stopped firing, and whether anyone
// was ever told about it.
func (s *Store) CloseIncident(id, resolved int64, muted bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.Exec(`UPDATE incidents SET resolved = ?, muted = ? WHERE id = ?`, resolved, muted, id)
	return err
}

// OpenIncidents lists the alerts still firing, oldest first.
func (s *Store) OpenIncidents() ([]Incident, error) {
	return s.incidents(`resolved = 0 ORDER BY fired, id`)
}

// Incidents lists alerts that fired since from, or are still firing,
// newest first, at most limit.
func (s *Store) Incidents(from int64, limit int) ([]Incident, error) {
	return s.incidents(`resolved = 0 OR fired >= ? OR resolved >= ? ORDER BY fired DESC, id DESC LIMIT ?`, from, from, limit)
}

func (s *Store) incidents(where string, args ...any) ([]Incident, error) {
	rows, err := s.db.Query(`SELECT `+incidentCols+` FROM incidents WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Incident{}
	for rows.Next() {
		var in Incident
		var detail string
		if err := rows.Scan(&in.ID, &in.Key, &in.Rule, &in.Host, &in.Fired, &in.Resolved, &in.Muted, &detail); err != nil {
			return nil, err
		}
		in.Detail = json.RawMessage(detail)
		out = append(out, in)
	}
	return out, rows.Err()
}
