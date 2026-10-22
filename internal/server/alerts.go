package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/scottzirkel/underdog/internal/logstore"
	"github.com/scottzirkel/underdog/internal/model"
	"github.com/scottzirkel/underdog/internal/store"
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
	Kind   string `json:"kind,omitempty"` // "logs"
	Query  string `json:"query,omitempty"`
	Window string `json:"window,omitempty"`
	Link   string `json:"link,omitempty"`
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
	notify    func(text string)

	mu     sync.Mutex
	states map[string]*AlertStatus
}

func NewAlerter(cfg AlertConfig, publicURL string, st *store.Store, logs *logstore.Store, log *slog.Logger) *Alerter {
	a := &Alerter{cfg: cfg, publicURL: strings.TrimRight(publicURL, "/"), store: st, logs: logs, log: log, states: map[string]*AlertStatus{}}
	a.notify = a.sendSlack
	return a
}

func (a *Alerter) Run(ctx context.Context) {
	t := time.NewTicker(a.cfg.EvalInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			a.Eval(now)
		}
	}
}

func (a *Alerter) Eval(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	nowTs := now.Unix()
	seen := map[string]bool{}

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

	// Series that vanished (host deleted or pruned) drop out quietly.
	for key := range a.states {
		if !seen[key] {
			delete(a.states, key)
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
		a.states[key] = &cur
		st = &cur
		if hold > 0 {
			return
		}
	case breach:
		st.Value = cur.Value
	case !breach && ok:
		delete(a.states, key)
		if st.State == "firing" {
			cur.Since = st.Since
			a.notify(a.message(cur, false, nowTs))
		}
		return
	default:
		return
	}
	if st.State == "pending" && nowTs-st.Since >= int64(hold.Seconds()) {
		st.State = "firing"
		a.notify(a.message(*st, true, nowTs))
	}
}

func (a *Alerter) message(s AlertStatus, firing bool, nowTs int64) string {
	if s.Kind == "logs" {
		return a.logMessage(s, firing, nowTs)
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

func (a *Alerter) sendSlack(text string) {
	a.log.Info("alert", "text", text)
	if a.cfg.SlackWebhook == "" {
		return
	}
	go func() {
		body, _ := json.Marshal(map[string]string{"text": text})
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.SlackWebhook, bytes.NewReader(body))
		if err != nil {
			a.log.Error("slack webhook", "err", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			a.log.Error("slack webhook", "err", err)
			return
		}
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			a.log.Error("slack webhook", "status", resp.Status)
		}
	}()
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
