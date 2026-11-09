package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stravan-labs/logging-camp/internal/model"
)

// An Event marks a moment worth seeing on every chart, such as a deploy,
// so a spike can be read against what changed just before it.
type Event struct {
	ID      int64             `json:"id"`
	Ts      int64             `json:"ts"`   // unix seconds
	Kind    string            `json:"kind"` // deploy, restart or note
	Title   string            `json:"title"`
	Host    string            `json:"host,omitempty"`    // for one host's charts; empty for all
	Service string            `json:"service,omitempty"` // the app it's about, if any
	Tags    map[string]string `json:"tags,omitempty"`
	Auto    bool              `json:"auto,omitempty"` // noticed by Logging Camp rather than sent
}

// EventKinds are the kinds an event may be sent with. Restarts are only
// noticed, never sent.
var EventKinds = []string{"deploy", "note"}

const eventCols = `id, ts, kind, title, host, service, tags, auto`

// AddEvent stores an event and returns it with its ID.
func (s *Store) AddEvent(e Event) (Event, error) {
	if e.Title = strings.TrimSpace(e.Title); e.Title == "" || len(e.Title) > 300 {
		return e, fmt.Errorf("%w: an event needs a title of up to 300 characters", ErrInvalid)
	}
	if e.Host != "" && !model.ValidName(e.Host) {
		return e, fmt.Errorf("%w: host %q", ErrInvalid, e.Host)
	}
	tags, ok := model.CleanTags(e.Tags)
	if !ok {
		return e, fmt.Errorf("%w: bad event tags", ErrInvalid)
	}
	e.Tags = tags
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return e, insertEvent(s.db, &e)
}

func insertEvent(db interface {
	QueryRow(string, ...any) *sql.Row
}, e *Event) error {
	tags := ""
	if len(e.Tags) > 0 {
		b, _ := json.Marshal(e.Tags)
		tags = string(b)
	}
	return db.QueryRow(`INSERT INTO events (ts, kind, title, host, service, tags, auto) VALUES (?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		e.Ts, e.Kind, e.Title, e.Host, e.Service, tags, e.Auto).Scan(&e.ID)
}

// Events lists events from from to to (unix seconds), oldest first, at most
// 500. With a host, it lists that host's events and the ones meant for
// every chart: those with neither a host nor a service.
func (s *Store) Events(from, to int64, host string) ([]Event, error) {
	where, args := `ts >= ? AND ts <= ?`, []any{from, to}
	if host != "" {
		where += ` AND (host = ? OR (host = '' AND service = ''))`
		args = append(args, host)
	}
	rows, err := s.db.Query(`SELECT `+eventCols+` FROM events WHERE `+where+` ORDER BY ts, id LIMIT 500`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var tags string
		if err := rows.Scan(&e.ID, &e.Ts, &e.Kind, &e.Title, &e.Host, &e.Service, &tags, &e.Auto); err != nil {
			return nil, err
		}
		if tags != "" {
			json.Unmarshal([]byte(tags), &e.Tags)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// DeleteEvent removes an event, such as a marker sent by mistake.
func (s *Store) DeleteEvent(id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	res, err := s.db.Exec(`DELETE FROM events WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// NoteVersion records the version an app reports, as OpenTelemetry's
// service.version, and adds a deploy event when it changes. The first
// version seen for an app is only recorded: it says nothing about when the
// app was deployed.
func (s *Store) NoteVersion(service, env, version string, ts int64) (bool, error) {
	if service == "" || version == "" {
		return false, nil
	}
	key := service + "\x00" + env
	s.mu.RLock()
	prev, known := s.versions[key]
	s.mu.RUnlock()
	if known && prev == version {
		return false, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if cur, ok := s.versions[key]; ok && cur == version {
		return false, nil // another request got here first
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO versions (service, env, version, seen) VALUES (?, ?, ?, ?)
		ON CONFLICT (service, env) DO UPDATE SET version = excluded.version, seen = excluded.seen`, service, env, version, ts); err != nil {
		return false, err
	}
	if known {
		e := Event{Ts: ts, Kind: "deploy", Service: service, Auto: true, Title: fmt.Sprintf("%s %s deployed (was %s)", service, version, prev)}
		if env != "" {
			e.Tags = map[string]string{"env": env}
		}
		if err := insertEvent(tx, &e); err != nil {
			return false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	s.mu.Lock()
	s.versions[key] = version
	s.mu.Unlock()
	return known, nil
}

func (s *Store) loadVersions() error {
	rows, err := s.db.Query(`SELECT service, env, version FROM versions`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var service, env, version string
		if err := rows.Scan(&service, &env, &version); err != nil {
			return err
		}
		s.versions[service+"\x00"+env] = version
	}
	return rows.Err()
}
