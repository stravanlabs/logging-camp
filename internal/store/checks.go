package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

// A Check is an uptime check the server runs: an HTTP(S) request, or a
// TCP connection for tcp://host:port.
type Check struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Every    int64  `json:"every"`              // seconds between checks
	Expect   int    `json:"expect,omitempty"`   // HTTP status; 0 accepts any below 400
	Contains string `json:"contains,omitempty"` // text the response body must contain
	Created  int64  `json:"created"`
}

// CheckResult is one run of a check.
type CheckResult struct {
	Ts          int64   `json:"ts"` // unix seconds
	OK          bool    `json:"ok"`
	Ms          float64 `json:"ms"`
	Code        int     `json:"code,omitempty"`         // HTTP status
	Error       string  `json:"error,omitempty"`        // why it failed
	CertExpires int64   `json:"cert_expires,omitempty"` // when the TLS certificate ends, unix seconds
}

func (c *Check) clean() error {
	c.Name, c.URL, c.Contains = strings.TrimSpace(c.Name), strings.TrimSpace(c.URL), strings.TrimSpace(c.Contains)
	if c.Name == "" || len(c.Name) > 100 {
		return fmt.Errorf("%w: a check needs a name of up to 100 characters", ErrInvalid)
	}
	u, err := url.Parse(c.URL)
	switch {
	case err != nil || u.Host == "" || len(c.URL) > 2000:
		return fmt.Errorf("%w: the URL should look like https://example.com/health or tcp://db:5432", ErrInvalid)
	case u.Scheme == "tcp":
		if _, port, err := net.SplitHostPort(u.Host); err != nil || port == "" {
			return fmt.Errorf("%w: a tcp check needs a port, like tcp://db:5432", ErrInvalid)
		}
		if c.Expect != 0 || c.Contains != "" {
			return fmt.Errorf("%w: a tcp check can't expect a status or text", ErrInvalid)
		}
	case u.Scheme != "http" && u.Scheme != "https":
		return fmt.Errorf("%w: the URL must start with https://, http:// or tcp://", ErrInvalid)
	}
	if c.Every < 10 || c.Every > 3600 {
		return fmt.Errorf("%w: checks run every 10 seconds to an hour", ErrInvalid)
	}
	if c.Expect != 0 && (c.Expect < 100 || c.Expect > 599) {
		return fmt.Errorf("%w: the expected status must be an HTTP status, like 200", ErrInvalid)
	}
	if len(c.Contains) > 200 {
		return fmt.Errorf("%w: the text to look for can be up to 200 characters", ErrInvalid)
	}
	return nil
}

// SaveCheck adds a check, or updates it when c.ID is set.
func (s *Store) SaveCheck(c Check) (Check, error) {
	if err := c.clean(); err != nil {
		return c, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var err error
	if c.ID == 0 {
		err = s.db.QueryRow(`INSERT INTO checks (name, url, every, expect, contains, created) VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
			c.Name, c.URL, c.Every, c.Expect, c.Contains, c.Created).Scan(&c.ID)
	} else {
		err = s.db.QueryRow(`UPDATE checks SET name = ?, url = ?, every = ?, expect = ?, contains = ? WHERE id = ? RETURNING created`,
			c.Name, c.URL, c.Every, c.Expect, c.Contains, c.ID).Scan(&c.Created)
	}
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return c, fmt.Errorf("%w: there's already a check named %q", ErrInvalid, c.Name)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// Checks lists every check by name.
func (s *Store) Checks() ([]Check, error) {
	rows, err := s.db.Query(`SELECT id, name, url, every, expect, contains, created FROM checks ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Check{}
	for rows.Next() {
		var c Check
		if err := rows.Scan(&c.ID, &c.Name, &c.URL, &c.Every, &c.Expect, &c.Contains, &c.Created); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteCheck removes a check and its results.
func (s *Store) DeleteCheck(id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM checks WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`DELETE FROM check_results WHERE check_id = ?`, id); err != nil {
		return err
	}
	return tx.Commit()
}

// AddCheckResult stores one run of a check.
func (s *Store) AddCheckResult(id int64, r CheckResult) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.db.Exec(`INSERT INTO check_results (check_id, ts, ok, ms, code, error, cert_expires) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, r.Ts, r.OK, r.Ms, r.Code, r.Error, r.CertExpires)
	return err
}

// CheckBucket sums up a check's runs over one step.
type CheckBucket struct {
	Up   int     `json:"up"`
	Down int     `json:"down"`
	Ms   float64 `json:"ms"` // average, over every run
}

// CheckHistory is a check's runs from from to to, in buckets of step
// seconds, plus its newest run.
type CheckHistory struct {
	Buckets []CheckBucket `json:"buckets"`
	Last    *CheckResult  `json:"last"`
}

// CheckHistories sums up every check's runs, keyed by check ID.
func (s *Store) CheckHistories(from, to, step int64) (map[int64]*CheckHistory, error) {
	n := (to - from + step - 1) / step
	if step <= 0 || n <= 0 || n > 2000 {
		return nil, fmt.Errorf("%w: too many buckets", ErrInvalid)
	}
	out := map[int64]*CheckHistory{}
	get := func(id int64) *CheckHistory {
		if out[id] == nil {
			out[id] = &CheckHistory{Buckets: make([]CheckBucket, n)}
		}
		return out[id]
	}
	rows, err := s.db.Query(`SELECT check_id, (ts - ?) / ?, sum(ok), count(*), avg(ms) FROM check_results
		WHERE ts >= ? AND ts < ? GROUP BY 1, 2`, from, step, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, b int64
		var up, all int
		var ms float64
		if err := rows.Scan(&id, &b, &up, &all, &ms); err != nil {
			return nil, err
		}
		if b >= 0 && b < n {
			get(id).Buckets[b] = CheckBucket{Up: up, Down: all - up, Ms: ms}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	last, err := s.db.Query(`SELECT check_id, ts, ok, ms, code, error, cert_expires FROM check_results
		WHERE rowid IN (SELECT max(rowid) FROM check_results GROUP BY check_id)`)
	if err != nil {
		return nil, err
	}
	defer last.Close()
	for last.Next() {
		var id int64
		var r CheckResult
		if err := last.Scan(&id, &r.Ts, &r.OK, &r.Ms, &r.Code, &r.Error, &r.CertExpires); err != nil {
			return nil, err
		}
		get(id).Last = &r
	}
	return out, last.Err()
}

// RecentCheckResults lists a check's newest n runs, newest first.
func (s *Store) RecentCheckResults(id int64, n int) ([]CheckResult, error) {
	rows, err := s.db.Query(`SELECT ts, ok, ms, code, error, cert_expires FROM check_results
		WHERE check_id = ? ORDER BY ts DESC, rowid DESC LIMIT ?`, id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CheckResult
	for rows.Next() {
		var r CheckResult
		if err := rows.Scan(&r.Ts, &r.OK, &r.Ms, &r.Code, &r.Error, &r.CertExpires); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
