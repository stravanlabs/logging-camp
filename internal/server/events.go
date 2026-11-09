package server

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
)

// Events are the markers on every chart: deploys sent from CI, plus host
// restarts and app version changes that Logging Camp notices by itself.

// handleAddEvent stores an event sent with an API key, such as
// {"title": "api v42 deployed"} from a deploy script.
func (s *Server) handleAddEvent(w http.ResponseWriter, r *http.Request) {
	if !jsonBody(w, r) {
		return
	}
	var e store.Event
	if !decodeJSON(w, r, &e) {
		return
	}
	e.ID, e.Auto = 0, false
	if e.Kind == "" {
		e.Kind = "deploy"
	}
	if !slices.Contains(store.EventKinds, e.Kind) {
		writeError(w, http.StatusBadRequest, "kind must be deploy or note")
		return
	}
	now := s.now().Unix()
	if e.Ts > 1e12 {
		e.Ts /= 1000 // milliseconds
	}
	if e.Ts <= 0 || e.Ts > now+300 {
		e.Ts = now
	}
	saved, err := s.store.AddEvent(e)
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), store.ErrInvalid.Error()+": "))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

// handleEvents lists events in range=6h, or from/to in unix seconds. With
// host, it lists the events that belong on that host's charts.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	to := s.now().Unix()
	from := to - 3600
	if rng := v.Get("range"); rng != "" {
		d, err := time.ParseDuration(rng)
		if err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "range must be a duration like 1h or 30m")
			return
		}
		from = to - int64(d.Seconds())
	}
	for name, dst := range map[string]*int64{"from": &from, "to": &to} {
		if raw := v.Get(name); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, name+" must be an integer (unix seconds)")
				return
			}
			*dst = n
		}
	}
	list, err := s.store.Events(from, to, v.Get("host"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": list})
}

func (s *Server) handleDeleteEvent(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil {
		err = s.store.DeleteEvent(id)
	}
	if errors.Is(err, store.ErrNotFound) || id <= 0 {
		writeError(w, http.StatusNotFound, "no such event")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// appVersion is the version an app reported in one export.
type appVersion struct{ service, env, version string }

// noteVersions records the versions apps report, which adds a deploy event
// when one changes. A failure is only logged: the data itself was stored.
func (s *Server) noteVersions(seen map[appVersion]bool) {
	for v := range seen {
		if _, err := s.store.NoteVersion(v.service, v.env, v.version, s.now().Unix()); err != nil {
			s.log.Error("note app version", "service", v.service, "err", err)
		}
	}
}

func spanVersions(spans []model.Span) map[appVersion]bool {
	seen := map[appVersion]bool{}
	for _, sp := range spans {
		if ver := sp.Attrs["service.version"]; ver != "" && sp.Service != "" {
			env := sp.Attrs["deployment.environment.name"]
			if env == "" {
				env = sp.Attrs["deployment.environment"]
			}
			seen[appVersion{sp.Service, env, ver}] = true
		}
	}
	return seen
}

func logVersions(payloads []model.LogPayload) map[appVersion]bool {
	seen := map[appVersion]bool{}
	for _, p := range payloads {
		for _, l := range p.Lines {
			if ver, svc := l.Tags["version"], l.Tags["service"]; ver != "" && svc != "" {
				seen[appVersion{svc, l.Tags["env"], ver}] = true
			}
		}
	}
	return seen
}
