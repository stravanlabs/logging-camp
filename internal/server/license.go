package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stravanlabs/logging-camp/internal/license"
	"github.com/stravanlabs/logging-camp/internal/model"
)

// licenseURL explains the free limit and how to get a key.
const licenseURL = "https://github.com/stravanlabs/logging-camp#pricing"

// licenseState is what the server makes of its license key.
type licenseState struct {
	license.License
	active   bool   // the key lifts the host limit
	checking bool   // Polar hasn't answered yet
	problem  string // why a key that was given isn't in use
}

// licenseNote is where the store keeps Polar's last answer.
const licenseNote = "license"

// licenseRecord is that answer. With it, a server only asks about a key once
// in each version it runs, and a license outlives any outage at Polar.
type licenseRecord struct {
	Key     string          `json:"key"` // a hash, not the key
	Version string          `json:"version"`
	License license.License `json:"license"`
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(license.Clean(key)))
	return hex.EncodeToString(sum[:])
}

func (s *Server) setLicense(st licenseState) {
	s.license.Store(&st)
	if st.active {
		s.store.SetHostLimit(0)
	} else {
		s.store.SetHostLimit(license.FreeHosts)
	}
}

// loadLicense works out the license from what's on this server, and reports
// whether Polar must be asked too. A bad key is reported rather than fatal: a
// typo in it must not stop a team's monitoring.
func (s *Server) loadLicense() (ask bool) {
	key := license.Clean(s.cfg.LicenseKey)
	switch {
	case key == "":
		s.setLicense(licenseState{})
	case license.IsBought(key):
		rec, ok := s.licenseRecord(key)
		if !ok {
			s.setLicense(licenseState{checking: true})
			return true
		}
		s.setLicense(licenseFor(rec.License, s.cfg.Released))
		return rec.Version != s.version
	default:
		l, err := license.Parse(key)
		if err != nil {
			s.setLicense(licenseState{problem: err.Error()})
		} else {
			s.setLicense(licenseFor(l, s.cfg.Released))
		}
	}
	return false
}

func (s *Server) licenseRecord(key string) (licenseRecord, bool) {
	var rec licenseRecord
	raw, err := s.store.Meta(licenseNote)
	if err != nil {
		s.log.Error("read the license note", "err", err)
		return rec, false
	}
	return rec, json.Unmarshal([]byte(raw), &rec) == nil && rec.Key == hashKey(key)
}

func licenseFor(l license.License, released string) licenseState {
	st := licenseState{License: l, active: l.Covers(released)}
	if !st.active {
		st.problem = fmt.Sprintf("the license covers versions released up to %s, and this one was released on %s. "+
			"Renew it, or go back to a version it covers", l.UpdatesUntil, released)
	}
	return st
}

// licenseRetry is how long to wait when Polar can't be reached.
var licenseRetry = 5 * time.Minute

// licenseLoop asks Polar about the key until it gets an answer.
func (s *Server) licenseLoop(ctx context.Context) {
	for !s.askPolar(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(licenseRetry):
		}
	}
	s.logLicense()
}

// askPolar checks the key once, and reports whether it got an answer.
func (s *Server) askPolar(ctx context.Context) bool {
	key := s.cfg.LicenseKey
	l, err := s.polar.Check(ctx, key)
	switch {
	case err == nil:
		raw, _ := json.Marshal(licenseRecord{Key: hashKey(key), Version: s.version, License: l})
		if err := s.store.SetMeta(licenseNote, string(raw)); err != nil {
			s.log.Error("save the license note", "err", err)
		}
		s.setLicense(licenseFor(l, s.cfg.Released))
		return true
	case errors.Is(err, license.ErrUnknownKey):
		if err := s.store.SetMeta(licenseNote, ""); err != nil {
			s.log.Error("save the license note", "err", err)
		}
		s.setLicense(licenseState{problem: err.Error()})
		return true
	case ctx.Err() != nil:
		return false
	}
	s.log.Warn("couldn't check the license key with Polar; trying again", "in", licenseRetry, "err", err)
	if s.license.Load().checking { // no earlier answer to go by
		s.setLicense(licenseState{checking: true, problem: "it couldn't be checked with Polar (" + err.Error() + "). The server keeps trying"})
	}
	return false
}

func (s *Server) logLicense() {
	st := s.license.Load()
	if st.active {
		s.log.Info("licensed", "name", st.Name, "kind", st.Kind, "updates_until", st.UpdatesUntil)
	}
	if st.problem != "" {
		s.log.Warn("the license key isn't in use. Hosts already known keep working, but new ones past the free limit are refused",
			"why", st.problem, "limit", license.FreeHosts)
	}
}

// refusedFor is how long a refused machine is listed after its last try.
// Agents try again every minute.
const refusedFor = 5 * time.Minute

// maxRefused caps the list, since names come from whoever has an API key.
const maxRefused = 100

// refusals remembers machines turned away by the host limit, so the
// dashboard can name them.
type refusals struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// add notes a refusal, and reports whether the machine is new to the list.
func (r *refusals) add(host string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire(now)
	_, known := r.last[host]
	if !known && len(r.last) >= maxRefused {
		return false
	}
	if r.last == nil {
		r.last = map[string]time.Time{}
	}
	r.last[host] = now
	return !known
}

func (r *refusals) remove(host string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.last, host)
}

func (r *refusals) hosts(now time.Time) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.expire(now)
	out := make([]string, 0, len(r.last))
	for h := range r.last {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

func (r *refusals) expire(now time.Time) {
	for h, t := range r.last {
		if now.Sub(t) > refusedFor {
			delete(r.last, h)
		}
	}
}

// refuseHost answers an agent that the host limit turns away. 402 is only
// used for this, so the agent can tell it from an outage.
func (s *Server) refuseHost(w http.ResponseWriter, host string) {
	if s.refused.add(host, s.now()) {
		s.log.Warn("not monitoring a new host: the free limit is reached", "host", host, "limit", license.FreeHosts, "more", licenseURL)
	}
	writeError(w, http.StatusPaymentRequired, fmt.Sprintf("host limit reached: without a license key, Logging Camp monitors up to %d hosts. "+
		"Add a key to the server, or remove a host you no longer need. See %s", license.FreeHosts, licenseURL))
}

// agentLogsAllowed reports whether to take a log batch. Only agents count
// toward the limit; apps and scripts may send logs under any name.
func (s *Server) agentLogsAllowed(r *http.Request, host string) bool {
	return !strings.HasPrefix(r.UserAgent(), "loggingcamp-agent/") || !model.ValidName(host) || s.store.HostAllowed(host, s.now())
}

func (s *Server) handleLicense(w http.ResponseWriter, r *http.Request) {
	now, st := s.now(), s.license.Load()
	writeJSON(w, http.StatusOK, map[string]any{
		"active":        st.active,
		"checking":      st.checking,
		"name":          st.Name,
		"kind":          st.Kind,
		"updates_until": st.UpdatesUntil,
		"problem":       st.problem,
		"free_hosts":    license.FreeHosts,
		"hosts":         s.store.AgentHosts(now),
		"refused":       s.refused.hosts(now),
		"url":           licenseURL,
	})
}
