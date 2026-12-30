// Package server is the Logging Camp HTTP server: ingest, query API, alerting
// and the embedded dashboard.
package server

import (
	"compress/gzip"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/stravanlabs/logging-camp/internal/license"
	"github.com/stravanlabs/logging-camp/internal/logstore"
	"github.com/stravanlabs/logging-camp/internal/model"
	"github.com/stravanlabs/logging-camp/internal/otlp"
	"github.com/stravanlabs/logging-camp/internal/store"
	"github.com/stravanlabs/logging-camp/internal/tracestore"
)

const maxIngestBytes = 16 << 20

type Server struct {
	cfg     Config
	store   *store.Store
	logs    *logstore.Store
	traces  *tracestore.Store
	alerter *Alerter
	checker *Checker
	metrics *otlp.MetricConverter
	log     *slog.Logger
	web     fs.FS
	logins  *loginLimiter
	// proxies are the trusted_proxies, and signedInToken the value of the
	// signed-in cookie; see logins.go.
	proxies       []netip.Prefix
	signedInToken string
	proxyWarning  sync.Once
	version       string
	license       atomic.Pointer[licenseState]
	polar         license.Polar
	askLicense    bool // the key must be checked with Polar
	refused       refusals
	now           func() time.Time
	// otlpSlots holds one token per OTLP request being read and decoded.
	otlpSlots chan struct{}
}

// maxOTLPAtOnce caps how many OTLP requests are read and decoded at once.
// Each can take up to about 200 MB, so this bounds the total.
const maxOTLPAtOnce = 4

// otlpWait is how long an OTLP request waits for a slot.
var otlpWait = 10 * time.Second

// limitOTLP makes an OTLP request wait for a free slot. After otlpWait it
// answers 503, which OpenTelemetry senders retry later.
func (s *Server) limitOTLP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wait := time.NewTimer(otlpWait)
		defer wait.Stop()
		select {
		case s.otlpSlots <- struct{}{}:
			defer func() { <-s.otlpSlots }()
			next.ServeHTTP(w, r)
		case <-wait.C:
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, "busy; retry shortly")
		case <-r.Context().Done():
		}
	})
}

func New(cfg Config, st *store.Store, logs *logstore.Store, traces *tracestore.Store, web fs.FS, version string, log *slog.Logger) *Server {
	s := &Server{
		cfg:     cfg,
		store:   st,
		logs:    logs,
		traces:  traces,
		alerter: NewAlerter(cfg.Alerts, cfg.PublicURL, st, logs, log),
		checker: NewChecker(st, log, cfg.Checks.Private != "off"),
		metrics: otlp.NewMetricConverter(),
		log:     log,
		web:     web,
		version: version,
		polar:   license.NewPolar(),
		now:     time.Now,

		otlpSlots: make(chan struct{}, maxOTLPAtOnce),
		logins:    newLoginLimiter(),
	}
	s.askLicense = s.loadLicense()
	s.alerter.checks = s.checker.Statuses
	s.proxies, _ = parseProxies(cfg.TrustedProxies) // checked by LoadConfig
	if cfg.UI.Auth != "off" && cfg.UI.Username != "" && cfg.UI.Password != "" {
		s.signedInToken = signedInToken(cfg.UI.Username, cfg.UI.Password)
	}
	return s
}

// Run serves HTTP and runs the alerting and retention loops until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	if err := s.movePatterns(); err != nil {
		s.log.Error("move saved searches to new log patterns", "err", err)
	}
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go s.alerter.Run(ctx)
	go s.checker.Run(ctx)
	go s.pruneLoop(ctx)
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	s.log.Info("Logging Camp server listening", "addr", s.cfg.Listen, "db", s.cfg.DB, "retention", s.cfg.Retention,
		"logs", s.cfg.LogsDir(), "log_retention", s.cfg.Logs.Retention, "log_redact", s.cfg.Logs.Redact != "off",
		"traces", s.cfg.TracesDir(), "trace_retention", s.cfg.Traces.Retention,
		"rules", len(s.cfg.Alerts.Rules), "slack", s.cfg.Alerts.SlackWebhook != "", "ui_auth", s.cfg.UI.Auth != "off")
	if s.askLicense {
		go safely(s.log, "checking the license", func() { s.licenseLoop(ctx) })
	} else {
		s.logLicense()
	}
	if s.cfg.UI.Auth == "off" {
		s.log.Warn("the dashboard has no login (ui.auth: off). Anyone who can reach this server can read its logs and change its settings")
	} else if len(s.cfg.UI.Password) < 12 {
		s.log.Warn("the dashboard password is short. Use 12 characters or more on a server others can reach")
	}
	tls := s.cfg.TLSCert != ""
	if !tls && plainPublicURL(s.cfg.PublicURL) {
		s.log.Warn("public_url uses http://, so the dashboard password and API keys travel unencrypted. " +
			"Put an HTTPS proxy in front of the server, or set tls_cert and tls_key")
	}
	var err error
	if tls {
		err = srv.ListenAndServeTLS(s.cfg.TLSCert, s.cfg.TLSKey)
	} else {
		err = srv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// plainPublicURL reports whether people reach the server over plain HTTP
// from another machine.
func plainPublicURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	switch h := u.Hostname(); h {
	case "localhost", "127.0.0.1", "::1":
		return false
	default:
		return !strings.HasSuffix(h, ".localhost")
	}
}

// safely runs f and logs a panic instead of letting it end the server. The
// background loops use it: one bad saved search or check must not take the
// whole server down, again after every restart.
func safely(log *slog.Logger, what string, f func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Error("recovered from a crash", "in", what, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
		}
	}()
	f()
}

// pruneLoop drops old points hourly, and old log days every ten minutes
// so a size cap catches up quickly when logs get busy.
func (s *Server) pruneLoop(ctx context.Context) {
	prunePoints := func() {
		cutoff := s.now().Add(-s.cfg.Retention).Unix()
		n, err := s.store.Prune(cutoff)
		if err != nil {
			s.log.Error("prune", "err", err)
		} else if n > 0 {
			s.log.Info("pruned old points", "deleted", n)
		}
	}
	pruneLogs := func() {
		removed, err := s.logs.Prune(s.now(), s.cfg.Logs.MaxBytes)
		if err != nil {
			s.log.Error("prune logs", "err", err)
		} else if len(removed) > 0 {
			s.log.Info("deleted old log files", "files", removed)
		}
		removed, err = s.traces.Prune(s.now(), s.cfg.Traces.MaxBytes)
		if err != nil {
			s.log.Error("prune traces", "err", err)
		} else if len(removed) > 0 {
			s.log.Info("deleted old trace files", "files", removed)
		}
	}
	safely(s.log, "pruning", prunePoints)
	safely(s.log, "pruning", pruneLogs)
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for i := 1; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			safely(s.log, "pruning", pruneLogs)
			if i%6 == 0 {
				safely(s.log, "pruning", prunePoints)
			}
		}
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	mux.Handle("POST /api/v1/ingest", s.requireKey(http.HandlerFunc(s.handleIngest)))
	mux.Handle("POST /api/v1/logs", s.requireKey(http.HandlerFunc(s.handleLogIngest)))
	// OpenTelemetry SDKs append /v1/logs to the endpoint they're given.
	mux.Handle("POST /v1/logs", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPLogs))))
	mux.Handle("POST /otlp/v1/logs", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPLogs))))
	mux.Handle("POST /v1/metrics", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPMetrics))))
	mux.Handle("POST /otlp/v1/metrics", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPMetrics))))
	mux.Handle("POST /v1/traces", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPTraces))))
	mux.Handle("POST /otlp/v1/traces", s.requireKey(s.limitOTLP(http.HandlerFunc(s.handleOTLPTraces))))
	mux.Handle("POST /api/v1/events", s.requireKey(http.HandlerFunc(s.handleAddEvent)))

	read := http.NewServeMux()
	read.HandleFunc("GET /api/v1/hosts", s.handleHosts)
	read.HandleFunc("GET /api/v1/hosts/{name}", s.handleHost)
	read.HandleFunc("DELETE /api/v1/hosts/{name}", s.handleDeleteHost)
	read.HandleFunc("GET /api/v1/metrics", s.handleMetrics)
	read.HandleFunc("GET /api/v1/query", s.handleQuery)
	read.HandleFunc("GET /api/v1/latest", s.handleLatest)
	read.HandleFunc("GET /api/v1/alerts", s.handleAlerts)
	read.HandleFunc("GET /api/v1/alerts/history", s.handleAlertHistory)
	read.HandleFunc("POST /api/v1/alerts/test", s.handleTestAlert)
	read.HandleFunc("POST /api/v1/silences", s.handleAddSilence)
	read.HandleFunc("GET /api/v1/pins", s.handlePins)
	read.HandleFunc("POST /api/v1/pins", s.handleAddPin)
	read.HandleFunc("DELETE /api/v1/pins/{id}", s.handleDeletePin)
	read.HandleFunc("GET /api/v1/checks", s.handleChecks)
	read.HandleFunc("POST /api/v1/checks", s.handleSaveCheck)
	read.HandleFunc("PUT /api/v1/checks/{id}", s.handleSaveCheck)
	read.HandleFunc("DELETE /api/v1/checks/{id}", s.handleDeleteCheck)
	read.HandleFunc("DELETE /api/v1/silences/{id}", s.handleDeleteSilence)
	read.HandleFunc("GET /api/v1/events", s.handleEvents)
	read.HandleFunc("DELETE /api/v1/events/{id}", s.handleDeleteEvent)
	read.HandleFunc("GET /api/v1/logs", s.handleLogs)
	read.HandleFunc("GET /api/v1/logs/histogram", s.handleLogHistogram)
	read.HandleFunc("GET /api/v1/logs/context", s.handleLogContext)
	read.HandleFunc("GET /api/v1/logs/facets", s.handleLogFacets)
	read.HandleFunc("GET /api/v1/logs/patterns", s.handleLogPatterns)
	read.HandleFunc("GET /api/v1/logs/patterns/{ids}", s.handlePatternsSeen)
	read.HandleFunc("GET /api/v1/logs/stats", s.handleLogStats)
	read.HandleFunc("GET /api/v1/logs/values", s.handleLogValues)
	read.HandleFunc("GET /api/v1/searches", s.handleSearches)
	read.HandleFunc("GET /api/v1/traces", s.handleTraces)
	read.HandleFunc("GET /api/v1/traces/{id}", s.handleTrace)
	read.HandleFunc("GET /api/v1/services", s.handleServices)
	read.HandleFunc("POST /api/v1/searches", s.handleSaveSearch)
	read.HandleFunc("PUT /api/v1/searches/{id}", s.handleSaveSearch)
	read.HandleFunc("DELETE /api/v1/searches/{id}", s.handleDeleteSearch)
	read.HandleFunc("GET /api/v1/license", s.handleLicense)
	read.HandleFunc("GET /api/v1/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": s.version})
	})
	if s.web != nil {
		read.Handle("GET /", http.FileServerFS(s.web))
	}
	mux.Handle("/", s.requireUI(read))
	return securityHeaders(logRequests(s.log, mux))
}

// securityHeaders stops other sites from showing the dashboard in a frame,
// where a hidden page could trick a signed-in user into clicking delete,
// and stops browsers from guessing content types.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) validKey(r *http.Request) bool {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		tok = r.Header.Get("X-Api-Key")
	}
	if tok == "" {
		return false
	}
	for _, k := range s.cfg.APIKeys {
		if subtle.ConstantTimeCompare([]byte(tok), []byte(k)) == 1 {
			return true
		}
	}
	return false
}

func (s *Server) requireKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.validKey(r) {
			writeError(w, http.StatusUnauthorized, "missing or invalid API key")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireUI asks for the dashboard login unless ui.auth is off. API keys
// don't work here: they sit on every agent and in apps' OTLP settings, so
// they may only send data in. A missing login fails closed. Too many wrong
// logins from one address make it wait (see loginLimiter).
func (s *Server) requireUI(next http.Handler) http.Handler {
	if s.cfg.UI.Auth == "off" {
		return next
	}
	user, pass := []byte(s.cfg.UI.Username), []byte(s.cfg.UI.Password)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="Logging Camp"`)
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		addr, now, signedIn := s.clientAddr(r), s.now(), s.signedIn(r)
		if wait := s.logins.wait(addr, now); wait > 0 && !signedIn {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait/time.Second)+1))
			writeError(w, http.StatusTooManyRequests, "too many wrong logins; wait a moment and try again")
			return
		}
		if len(user) > 0 && len(pass) > 0 && subtle.ConstantTimeCompare([]byte(u), user)&subtle.ConstantTimeCompare([]byte(p), pass) == 1 {
			if !signedIn {
				s.setSignedIn(w, r)
			}
			next.ServeHTTP(w, r)
			return
		}
		s.logins.fail(addr, now)
		s.warnUntrustedProxy(r)
		w.Header().Set("WWW-Authenticate", `Basic realm="Logging Camp"`)
		writeError(w, http.StatusUnauthorized, "authentication required")
	})
}

// body returns the request body, unzipped when it's gzipped, with a size cap.
func body(w http.ResponseWriter, r *http.Request) (io.ReadCloser, error) {
	b := http.MaxBytesReader(w, r.Body, maxIngestBytes)
	if r.Header.Get("Content-Encoding") != "gzip" {
		return b, nil
	}
	zr, err := gzip.NewReader(b)
	if err != nil {
		return nil, errors.New("bad gzip body")
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(zr, 4*maxIngestBytes), zr}, nil
}

// decodeJSON reads a JSON request body into v, answering 400 on failure.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := body(w, r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return false
	}
	defer b.Close()
	if err := json.NewDecoder(b).Decode(v); err != nil {
		code := http.StatusBadRequest
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			code = http.StatusRequestEntityTooLarge
		}
		writeError(w, code, "bad JSON: "+err.Error())
		return false
	}
	return true
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	var p model.Payload
	if !decodeJSON(w, r, &p) {
		return
	}
	n, err := s.store.Ingest(p, s.now())
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if errors.Is(err, store.ErrHostLimit) {
		s.refuseHost(w, p.Host)
		return
	}
	if err != nil {
		s.log.Error("ingest", "host", p.Host, "err", err)
		writeError(w, http.StatusInternalServerError, "could not store points")
		return
	}
	if p.Meta != nil {
		s.refused.remove(p.Host)
	}
	writeJSON(w, http.StatusOK, map[string]int{"accepted": n, "rejected": len(p.Points) - n})
}

// hostSummary is a host plus the handful of numbers the overview shows.
type hostSummary struct {
	store.Host
	Status string             `json:"status"` // up or down
	Stats  map[string]float64 `json:"stats"`
	Alerts int                `json:"alerts"`
}

var summaryMetrics = []string{"cpu.usage_pct", "mem.used_pct", "load.1", "disk.used_pct", "swap.used_pct"}

func (s *Server) summarize(h store.Host, firing map[string]int) hostSummary {
	hs := hostSummary{Host: h, Status: "up", Stats: map[string]float64{}, Alerts: firing[h.Name]}
	if s.now().Unix()-h.LastSeen > int64(s.cfg.Alerts.HostDownAfter.Seconds()) {
		hs.Status = "down"
	}
	for _, m := range summaryMetrics {
		for _, lv := range s.store.Latest(store.Filter{Metric: m, Host: h.Name}) {
			// Several disks: the fullest one is the one that matters.
			if cur, ok := hs.Stats[m]; !ok || lv.Value > cur {
				hs.Stats[m] = lv.Value
			}
		}
	}
	return hs
}

func (s *Server) firingByHost() map[string]int {
	out := map[string]int{}
	for _, a := range s.alerter.Active() {
		if a.State == "firing" && a.Kind != "check" {
			out[a.Host]++
		}
	}
	return out
}

func (s *Server) handleHosts(w http.ResponseWriter, r *http.Request) {
	firing := s.firingByHost()
	hosts := s.store.Hosts()
	out := make([]hostSummary, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, s.summarize(h, firing))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleHost(w http.ResponseWriter, r *http.Request) {
	h, ok := s.store.Host(r.PathValue("name"))
	if !ok {
		writeError(w, http.StatusNotFound, "no such host")
		return
	}
	writeJSON(w, http.StatusOK, s.summarize(h, s.firingByHost()))
}

func (s *Server) handleDeleteHost(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := s.store.Host(name); !ok {
		writeError(w, http.StatusNotFound, "no such host")
		return
	}
	if err := s.store.DeleteHost(name); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.logs.DeleteHost(name); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Metrics())
}

// filterFrom reads metric, host and repeated tag=key:value parameters.
func filterFrom(r *http.Request) (store.Filter, error) {
	q := r.URL.Query()
	f := store.Filter{Metric: q.Get("metric"), Host: q.Get("host")}
	if f.Metric == "" {
		return f, errors.New("metric is required")
	}
	for _, t := range q["tag"] {
		k, v, ok := strings.Cut(t, ":")
		if !ok || k == "" {
			return f, errors.New("tag must look like key:value")
		}
		if f.Tags == nil {
			f.Tags = map[string]string{}
		}
		f.Tags[k] = v
	}
	return f, nil
}

func (s *Server) handleQuery(w http.ResponseWriter, r *http.Request) {
	f, err := filterFrom(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q := r.URL.Query()
	now := s.now().Unix()
	query := store.Query{Filter: f, Agg: q.Get("agg"), To: now}
	// range=6h is shorthand for "the last six hours".
	if rng := q.Get("range"); rng != "" {
		d, err := time.ParseDuration(rng)
		if err != nil || d <= 0 {
			writeError(w, http.StatusBadRequest, "range must be a duration like 1h or 30m")
			return
		}
		query.From = now - int64(d.Seconds())
	}
	for name, dst := range map[string]*int64{"from": &query.From, "to": &query.To, "step": &query.Step} {
		if v := q.Get(name); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, name+" must be an integer (unix seconds)")
				return
			}
			*dst = n
		}
	}
	if q.Has("by") {
		query.By = []string{}
		for _, d := range strings.Split(q.Get("by"), ",") {
			if d = strings.TrimSpace(d); d != "" && d != "all" {
				query.By = append(query.By, d)
			}
		}
	}
	if query.From <= 0 || query.From >= query.To {
		query.From = query.To - 3600
	}
	if query.Step <= 0 {
		query.Step = store.AutoStep(query.From, query.To)
	}
	query.From -= query.From % query.Step
	res, err := s.store.Query(query)
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"from": query.From, "to": query.To, "step": query.Step, "series": res,
	})
}

func (s *Server) handleLatest(w http.ResponseWriter, r *http.Request) {
	f, err := filterFrom(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.store.Latest(f))
}

func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	rules := s.alerter.Rules()
	if rules == nil {
		rules = []Rule{}
	}
	searches, err := s.store.SavedSearches()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	alerting, err := s.searchRows(slices.DeleteFunc(searches, func(ss store.SavedSearch) bool { return ss.Alert == nil }))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	checks, err := s.store.Checks()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	now := s.now().Unix()
	silences, err := s.store.Silences(now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	active := s.alerter.Active()
	for i := range active {
		active[i].MutedUntil = silencedUntil(silences, active[i].Rule, active[i].Host, now)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active":          active,
		"rules":           rules,
		"searches":        alerting,
		"silences":        silences,
		"host_down_after": s.cfg.Alerts.HostDownAfter.String(),
		"slack":           s.cfg.Alerts.SlackWebhook != "",
		"destinations":    s.alerter.Destinations(),
		"checks":          len(checks),
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

// logRequests logs failed requests only; successful ingest every 10s per
// host would drown everything else. refuseHost logs its own refusals, once
// per host.
func logRequests(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, r)
		if sw.code >= 400 && sw.code != http.StatusPaymentRequired {
			log.Warn("request failed", "method", r.Method, "path", r.URL.Path, "status", sw.code, "remote", r.RemoteAddr)
		}
	})
}
