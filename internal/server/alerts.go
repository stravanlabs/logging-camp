package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logstore"
	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
)

const hostDownRule = "Host down"

// AlertStatus is one rule breaching on one series (or one silent host).
type AlertStatus struct {
	Rule      string            `json:"rule"`
	Host      string            `json:"host"`
	Tags      map[string]string `json:"tags,omitempty"`
	Metric    string            `json:"metric,omitempty"`
	State     string            `json:"state"` // pending or firing
	Value     float64           `json:"value"`
	Threshold float64           `json:"threshold"`
	Op        string            `json:"op,omitempty"`
	Since     int64             `json:"since"`

	// Log alerts: the search, its window, and a Logs page link to it.
	// Check alerts: the URL checked and why it failed; Host is the
	// check's name.
	Kind   string `json:"kind,omitempty"` // "logs" or "check"
	Query  string `json:"query,omitempty"`
	Window string `json:"window,omitempty"`
	Link   string `json:"link,omitempty"`
	Target string `json:"target,omitempty"`
	Error  string `json:"error,omitempty"`

	MutedUntil int64 `json:"muted_until,omitempty"` // a silence holds its notifications

	notified bool  // a firing message went out
	incident int64 // its row in the history
}

// Alerter evaluates rules against each series' newest value, Prometheus
// style: a rule must breach on every check for its "for" duration before it
// fires, and fires and resolves exactly once each.
type Alerter struct {
	cfg       AlertConfig
	publicURL string
	store     *store.Store
	logs      *logstore.Store
	log       *slog.Logger
	notify    func(Notice)
	dests     []destination
	checks    func() ([]CheckStatus, error) // uptime checks, if any

	mu       sync.Mutex
	states   map[string]*AlertStatus
	silences []store.Silence
}

func NewAlerter(cfg AlertConfig, publicURL string, st *store.Store, logs *logstore.Store, log *slog.Logger) *Alerter {
	a := &Alerter{cfg: cfg, publicURL: strings.TrimRight(publicURL, "/"), store: st, logs: logs, log: log, states: map[string]*AlertStatus{}}
	a.notify = a.send
	if cfg.SlackWebhook != "" {
		a.dests = append(a.dests, destination{name: "Slack", url: cfg.SlackWebhook, slack: true})
	}
	for _, u := range cfg.Webhooks {
		name := u
		if pu, err := url.Parse(u); err == nil {
			name = pu.Host // the path often holds a secret
		}
		a.dests = append(a.dests, destination{name: name, url: u})
	}
	for i := range a.dests {
		a.dests[i].queue = make(chan Notice, 100)
	}
	a.restore()
	return a
}

// restore picks up the alerts that were firing when the server stopped, so
// they aren't sent again, and their resolution is.
func (a *Alerter) restore() {
	open, err := a.store.OpenIncidents()
	if err != nil {
		a.log.Error("load firing alerts", "err", err)
		return
	}
	for _, in := range open {
		var st AlertStatus
		if err := json.Unmarshal(in.Detail, &st); err != nil {
			a.closeIncident(&AlertStatus{incident: in.ID}, in.Fired)
			continue
		}
		if prev, ok := a.states[in.Key]; ok {
			a.closeIncident(prev, in.Fired)
		}
		st.State, st.notified, st.incident = "firing", !in.Muted, in.ID
		a.states[in.Key] = &st
	}
}

func (a *Alerter) Run(ctx context.Context) {
	for _, d := range a.dests {
		go a.deliver(ctx, d)
	}
	t := time.NewTicker(a.cfg.EvalInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			safely(a.log, "alert evaluation", func() { a.Eval(now) })
		}
	}
}

func (a *Alerter) Eval(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	nowTs := now.Unix()
	seen := map[string]bool{}
	if sils, err := a.store.Silences(nowTs); err != nil {
		a.log.Error("silences", "err", err) // keep the last list
	} else {
		a.silences = sils
	}

	down := map[string]bool{}
	silentAfter := int64(a.cfg.HostDownAfter.Seconds())
	for _, h := range a.store.Hosts() {
		if nowTs-h.LastSeen > silentAfter {
			down[h.Name] = true
		}
		key := hostDownRule + "\x00" + h.Name
		seen[key] = true
		a.step(key, down[h.Name], 0, nowTs, AlertStatus{
			Rule: hostDownRule, Host: h.Name, Value: float64(nowTs - h.LastSeen), Threshold: float64(silentAfter),
		})
	}

	for _, r := range a.cfg.Rules {
		if r.Metric == "" {
			continue
		}
		for _, lv := range a.store.Latest(store.Filter{Metric: r.Metric, Host: r.Host, Tags: r.Tags}) {
			key := r.Name + "\x00" + lv.Host + "\x00" + model.FormatTags(lv.Tags)
			seen[key] = true
			// A down host stops reporting. Freeze its rule states instead of
			// resolving them; the host-down alert already covers it.
			if down[lv.Host] {
				continue
			}
			a.step(key, r.breached(lv.Value), r.For, nowTs, AlertStatus{
				Rule: r.Name, Host: lv.Host, Tags: lv.Tags, Metric: r.Metric,
				Value: lv.Value, Threshold: r.Threshold, Op: r.Op,
			})
		}
	}

	for _, lr := range a.logRules() {
		seen[lr.key] = true
		q := lr.query
		q.To = now.UnixMilli() + 1
		q.From = q.To - lr.window.Milliseconds()
		n, err := a.logs.Count(q)
		if err != nil {
			a.log.Warn("log alert", "rule", lr.name, "err", err)
			continue
		}
		a.step(lr.key, Rule{Op: lr.op, Threshold: lr.threshold}.breached(float64(n)), lr.hold, nowTs, AlertStatus{
			Rule: lr.name, Host: q.Host, Kind: "logs", Query: q.Text, Window: shortDuration(lr.window), Link: lr.link,
			Value: float64(n), Threshold: lr.threshold, Op: lr.op,
		})
	}

	a.evalChecks(nowTs, seen)

	// Series that vanished (host deleted or pruned) drop out quietly.
	for key, st := range a.states {
		if !seen[key] {
			delete(a.states, key)
			a.closeIncident(st, nowTs)
		}
	}
}

// logRule is a log alert from the config file or a saved search.
type logRule struct {
	key, name    string
	query        logstore.Query
	window, hold time.Duration
	op           string
	threshold    float64
	link         string
}

func (a *Alerter) logRules() []logRule {
	var out []logRule
	for _, r := range a.cfg.Rules {
		if r.Logs == "" {
			continue
		}
		q := logstore.Query{Text: r.Logs, Host: r.Host, Tags: r.Tags}
		out = append(out, logRule{
			key: "logs\x00" + r.Name, name: r.Name, query: q, window: r.Window, hold: r.For,
			op: r.Op, threshold: r.Threshold, link: logsLink(q.Text, q.Host, "", ""),
		})
	}
	searches, err := a.store.SavedSearches()
	if err != nil {
		a.log.Error("saved searches", "err", err)
	}
	for _, ss := range searches {
		if ss.Alert == nil {
			continue
		}
		q := logstore.Query{Text: ss.Query, Host: ss.Host, Source: ss.Source}
		if ss.Levels != "" {
			q.Levels = strings.Split(ss.Levels, ",")
		}
		out = append(out, logRule{
			key: "search\x00" + strconv.FormatInt(ss.ID, 10), name: ss.Name, query: q, window: ss.Alert.WindowDuration(),
			op: ss.Alert.Op, threshold: ss.Alert.Threshold, link: logsLink(ss.Query, ss.Host, ss.Source, ss.Levels),
		})
	}
	return out
}

// logsLink is the Logs page fragment for a search.
func logsLink(text, host, source, levels string) string {
	v := url.Values{}
	for k, val := range map[string]string{"q": text, "host": host, "source": source, "level": levels} {
		if val != "" {
			v.Set(k, val)
		}
	}
	if len(v) == 0 {
		return "#/logs"
	}
	return "#/logs?" + strings.ReplaceAll(v.Encode(), "+", "%20")
}

// shortDuration writes 5m rather than 5m0s.
func shortDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func (a *Alerter) step(key string, breach bool, hold time.Duration, nowTs int64, cur AlertStatus) {
	st, ok := a.states[key]
	switch {
	case breach && !ok:
		cur.State, cur.Since = "pending", nowTs
		st = &cur
		a.states[key] = st
	case breach:
		st.Value = cur.Value
	case ok:
		delete(a.states, key)
		if st.State == "firing" {
			// Only a firing message that went out gets its resolution.
			if st.notified {
				cur.Since = st.Since
				a.notify(a.notice(cur, false, nowTs))
			}
			a.closeIncident(st, nowTs)
		}
		return
	default:
		return
	}
	switch {
	case st.State == "pending" && nowTs-st.Since >= int64(hold.Seconds()):
		st.State = "firing"
		a.announce(st, nowTs)
		in := store.Incident{Key: key, Rule: st.Rule, Host: st.Host, Fired: nowTs, Muted: !st.notified}
		in.Detail, _ = json.Marshal(st)
		id, err := a.store.OpenIncident(in)
		if err != nil {
			a.log.Error("alert history", "rule", st.Rule, "err", err)
		}
		st.incident = id
	case st.State == "firing" && !st.notified:
		a.announce(st, nowTs) // its silence ended while it was still firing
	}
}

// announce sends a firing message, unless a silence holds it.
func (a *Alerter) announce(st *AlertStatus, nowTs int64) {
	if silencedUntil(a.silences, st.Rule, st.Host, nowTs) == 0 {
		st.notified = true
		a.notify(a.notice(*st, true, nowTs))
	}
}

func (a *Alerter) closeIncident(st *AlertStatus, nowTs int64) {
	if st.incident == 0 {
		return
	}
	if err := a.store.CloseIncident(st.incident, nowTs, !st.notified); err != nil {
		a.log.Error("alert history", "rule", st.Rule, "err", err)
	}
}

// silencedUntil is when the last silence covering a rule on a host ends,
// or 0 if none does.
func silencedUntil(sils []store.Silence, rule, host string, nowTs int64) int64 {
	var until int64
	for _, sl := range sils {
		if sl.Rule == rule && (sl.Host == "" || sl.Host == host) && sl.Until > nowTs && sl.Until > until {
			until = sl.Until
		}
	}
	return until
}

// A Notice is one alert firing or resolving, as sent to Slack and to
// webhooks. Webhooks get it as JSON; Text is the Slack message, so a
// Slack-style chat webhook shows it as is.
type Notice struct {
	Status    string            `json:"status"` // firing, resolved or test
	Rule      string            `json:"rule"`
	Host      string            `json:"host,omitempty"`
	Tags      map[string]string `json:"tags,omitempty"`
	Metric    string            `json:"metric,omitempty"`
	Query     string            `json:"query,omitempty"`  // for log alerts
	Target    string            `json:"target,omitempty"` // for uptime checks: the URL
	Error     string            `json:"error,omitempty"`  // for uptime checks: why it failed
	Value     float64           `json:"value"`
	Op        string            `json:"op,omitempty"`
	Threshold float64           `json:"threshold"`
	Since     int64             `json:"since"` // when it started breaching, unix seconds
	At        int64             `json:"at"`
	URL       string            `json:"url,omitempty"`
	Text      string            `json:"text"`
}

func (a *Alerter) notice(s AlertStatus, firing bool, nowTs int64) Notice {
	n := Notice{Status: "resolved", Rule: s.Rule, Host: s.Host, Tags: s.Tags, Metric: s.Metric, Query: s.Query, Target: s.Target, Error: s.Error,
		Value: s.Value, Op: s.Op, Threshold: s.Threshold, Since: s.Since, At: nowTs, Text: a.message(s, firing, nowTs)}
	if firing {
		n.Status = "firing"
	}
	if a.publicURL != "" {
		if s.Link != "" {
			n.URL = a.publicURL + "/" + s.Link
		} else {
			n.URL = a.publicURL + "/#/host/" + s.Host
		}
	}
	return n
}

func (a *Alerter) message(s AlertStatus, firing bool, nowTs int64) string {
	switch s.Kind {
	case "logs":
		return a.logMessage(s, firing, nowTs)
	case "check":
		return a.checkMessage(s, firing, nowTs)
	}
	where := s.Host
	if t := model.FormatTags(s.Tags); t != "" {
		where += " (" + t + ")"
	}
	var b strings.Builder
	if firing {
		fmt.Fprintf(&b, ":rotating_light: *%s* is firing on %s", s.Rule, where)
		if s.Rule == hostDownRule {
			fmt.Fprintf(&b, ": no data for %s", time.Duration(s.Value)*time.Second)
		} else {
			fmt.Fprintf(&b, ": `%s` is %s (%s %s)", s.Metric, fmtNum(s.Value), s.Op, fmtNum(s.Threshold))
		}
	} else {
		fmt.Fprintf(&b, ":white_check_mark: *%s* resolved on %s after %s", s.Rule, where,
			time.Duration(nowTs-s.Since)*time.Second)
	}
	if a.publicURL != "" {
		fmt.Fprintf(&b, " <%s/#/host/%s|open>", a.publicURL, s.Host)
	}
	return b.String()
}

func (a *Alerter) logMessage(s AlertStatus, firing bool, nowTs int64) string {
	var b strings.Builder
	what := "all lines"
	if s.Query != "" {
		what = "`" + s.Query + "`"
	}
	if s.Host != "" {
		what += " on " + s.Host
	}
	if firing {
		lines := "lines"
		if s.Value == 1 {
			lines = "line"
		}
		fmt.Fprintf(&b, ":rotating_light: *%s* is firing: %s log %s matched %s in the last %s (%s %s)",
			s.Rule, fmtNum(s.Value), lines, what, s.Window, s.Op, fmtNum(s.Threshold))
	} else {
		fmt.Fprintf(&b, ":white_check_mark: *%s* resolved after %s", s.Rule, time.Duration(nowTs-s.Since)*time.Second)
	}
	if a.publicURL != "" {
		fmt.Fprintf(&b, " <%s/%s|open>", a.publicURL, s.Link)
	}
	return b.String()
}

func fmtNum(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	return s
}

// A destination is somewhere notices go: Slack, or a webhook that gets
// the Notice as JSON. Each has its own queue, so messages arrive in order
// and a slow one doesn't hold up the others.
type destination struct {
	name  string // safe to show; the URL itself may hold a secret
	url   string
	slack bool
	queue chan Notice
}

// retryWaits are the pauses before each delivery attempt.
var retryWaits = []time.Duration{0, 2 * time.Second, 10 * time.Second}

func (a *Alerter) send(n Notice) {
	a.log.Info("alert", "text", n.Text)
	for _, d := range a.dests {
		select {
		case d.queue <- n:
		default:
			a.log.Error("alert dropped: too many waiting", "to", d.name)
		}
	}
}

func (a *Alerter) deliver(ctx context.Context, d destination) {
	for {
		select {
		case <-ctx.Done():
			return
		case n := <-d.queue:
			var err error
			for _, wait := range retryWaits {
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				var se statusError
				if err = post(ctx, d, n); err == nil || (errors.As(err, &se) && se.code < 500) {
					break // sent, or it will never take this message
				}
			}
			if err != nil {
				a.log.Error("alert not delivered", "to", d.name, "rule", n.Rule, "err", err)
			}
		}
	}
}

type statusError struct {
	code   int
	status string
}

func (e statusError) Error() string { return e.status }

func post(ctx context.Context, d destination, n Notice) error {
	var body []byte
	if d.slack {
		body, _ = json.Marshal(map[string]string{"text": n.Text})
	} else {
		body, _ = json.Marshal(n)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.url, bytes.NewReader(body))
	if err != nil {
		return errors.New("bad URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "loggingcamp")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the URL and its secret
		}
		return err
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return statusError{resp.StatusCode, resp.Status}
	}
	return nil
}

// TestResult is how a test message went to one destination.
type TestResult struct {
	To    string `json:"to"`
	Error string `json:"error,omitempty"`
}

// Test sends a test message to every destination at once, so a new
// webhook can be checked without waiting for an alert.
func (a *Alerter) Test(ctx context.Context, now time.Time) []TestResult {
	n := Notice{Status: "test", Rule: "Test", At: now.Unix(), Text: ":wave: Test message from Logging Camp. Alerts will arrive here."}
	if a.publicURL != "" {
		n.URL = a.publicURL + "/#/alerts"
	}
	out := make([]TestResult, len(a.dests))
	var wg sync.WaitGroup
	for i, d := range a.dests {
		out[i].To = d.name
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := post(ctx, d, n); err != nil {
				out[i].Error = err.Error()
			}
		}()
	}
	wg.Wait()
	return out
}

// Destinations names where notices go.
func (a *Alerter) Destinations() []string {
	out := []string{}
	for _, d := range a.dests {
		out = append(out, d.name)
	}
	return out
}

// Active returns pending and firing alerts, firing first.
func (a *Alerter) Active() []AlertStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]AlertStatus, 0, len(a.states))
	for _, s := range a.states {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].State != out[j].State {
			return out[i].State == "firing"
		}
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		return out[i].Host < out[j].Host
	})
	return out
}

func (a *Alerter) Rules() []Rule { return a.cfg.Rules }
