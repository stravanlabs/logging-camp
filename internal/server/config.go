package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stravanlabs/logging-camp/internal/logparse"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Listen    string        `yaml:"listen"`
	DB        string        `yaml:"db"`
	Retention time.Duration `yaml:"retention"`
	// PublicURL is where people reach the UI. Alert messages link to it.
	PublicURL string `yaml:"public_url"`
	// TLSCert and TLSKey are PEM files. With both set, the server serves
	// HTTPS itself. Without them, put an HTTPS proxy in front of it.
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`
	// TrustedProxies lists the reverse proxies in front of the server, as
	// addresses or networks. Requests from them name the visitor in
	// X-Forwarded-For, so the wrong-login limit counts each visitor.
	TrustedProxies []string `yaml:"trusted_proxies"`
	APIKeys        []string `yaml:"api_keys"`
	// LicenseKey lifts the free host limit. LOGGINGCAMP_LICENSE_KEY fills it
	// in when the file leaves it empty.
	LicenseKey string `yaml:"license_key"`
	// Released is the day this version came out, such as 2026-12-29, which
	// decides whether the license covers it. The build sets it, not the file.
	Released string       `yaml:"-"`
	UI       UIConfig     `yaml:"ui"`
	Alerts   AlertConfig  `yaml:"alerts"`
	Logs     LogsConfig   `yaml:"logs"`
	Traces   TracesConfig `yaml:"traces"`
	Checks   ChecksConfig `yaml:"checks"`
}

// ChecksConfig controls uptime checks. Private is "on" (the default), which
// lets checks reach private and loopback addresses such as tcp://db:5432, or
// "off", which a hosted service needs. Cloud metadata services and other
// link-local addresses are always blocked.
type ChecksConfig struct {
	Private string `yaml:"private"`
}

// LogsConfig controls log storage: one SQLite file per day in Dir.
type LogsConfig struct {
	// Dir defaults to a folder next to the metrics database, such as
	// loggingcamp-logs/ beside loggingcamp.db.
	Dir string `yaml:"dir"`
	// Retention defaults to the metrics retention.
	Retention time.Duration `yaml:"retention"`
	// MaxSize caps disk use, such as "20GB". The oldest days are deleted
	// first. Empty means no cap.
	MaxSize  string `yaml:"max_size"`
	MaxBytes int64  `yaml:"-"`
	// Redact masks passwords, tokens, keys and card numbers in lines as
	// they arrive: "on" (the default) or "off". RedactKeys adds field names
	// to mask, such as email.
	Redact     string   `yaml:"redact"`
	RedactKeys []string `yaml:"redact_keys"`
}

// Redactor builds the masker the settings ask for; nil when it's off.
func (l LogsConfig) Redactor() *logparse.Redactor {
	if l.Redact == "off" {
		return nil
	}
	return logparse.NewRedactor(l.RedactKeys)
}

// LogsDir is where log files go. It's worked out late so that the --db
// flag moves the logs too.
func (c Config) LogsDir() string {
	if c.Logs.Dir != "" {
		return c.Logs.Dir
	}
	return strings.TrimSuffix(c.DB, filepath.Ext(c.DB)) + "-logs"
}

// TracesConfig controls span storage: one SQLite file per day in Dir.
// Secrets are masked as logs.redact says.
type TracesConfig struct {
	// Dir defaults to a folder next to the metrics database, such as
	// loggingcamp-traces/ beside loggingcamp.db.
	Dir string `yaml:"dir"`
	// Retention defaults to the logs retention.
	Retention time.Duration `yaml:"retention"`
	// MaxSize caps disk use, such as "20GB". Empty means no cap.
	MaxSize  string `yaml:"max_size"`
	MaxBytes int64  `yaml:"-"`
}

// TracesDir is where trace files go.
func (c Config) TracesDir() string {
	if c.Traces.Dir != "" {
		return c.Traces.Dir
	}
	return strings.TrimSuffix(c.DB, filepath.Ext(c.DB)) + "-traces"
}

// UIConfig turns on HTTP basic auth for the dashboard and read API.
// Leave both empty to run the UI open, e.g. behind a VPN or an
// authenticating proxy.
// UIConfig protects the dashboard and read API. Auth is "password" (the
// default), which needs Username and Password, or "off", for a server that a
// VPN or a login proxy already protects. LOGGINGCAMP_UI_USERNAME and
// LOGGINGCAMP_UI_PASSWORD fill in the login when the file leaves it empty.
type UIConfig struct {
	Auth     string `yaml:"auth"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

type AlertConfig struct {
	SlackWebhook  string        `yaml:"slack_webhook"`
	Webhooks      []string      `yaml:"webhooks"` // each gets every Notice as JSON
	HostDownAfter time.Duration `yaml:"host_down_after"`
	EvalInterval  time.Duration `yaml:"eval_interval"`
	Rules         []Rule        `yaml:"rules"`
}

// Rule is an alert rule from the config file. It watches a metric, or with
// Logs set, how many lines match a log search within Window.
type Rule struct {
	Name   string        `yaml:"name" json:"name"`
	Metric string        `yaml:"metric" json:"metric,omitempty"`
	Logs   string        `yaml:"logs" json:"logs,omitempty"`
	Window time.Duration `yaml:"window" json:"window,omitempty"`

	Host      string            `yaml:"host" json:"host,omitempty"`
	Tags      map[string]string `yaml:"tags" json:"tags,omitempty"`
	Op        string            `yaml:"op" json:"op"`
	Threshold float64           `yaml:"threshold" json:"threshold"`
	For       time.Duration     `yaml:"for" json:"for"`
}

func (r Rule) breached(v float64) bool {
	switch r.Op {
	case ">":
		return v > r.Threshold
	case ">=":
		return v >= r.Threshold
	case "<":
		return v < r.Threshold
	case "<=":
		return v <= r.Threshold
	case "==":
		return v == r.Threshold
	case "!=":
		return v != r.Threshold
	}
	return false
}

func DefaultConfig() Config {
	return Config{
		Listen:    ":8080",
		DB:        "loggingcamp.db",
		Retention: 7 * 24 * time.Hour,
		Alerts: AlertConfig{
			HostDownAfter: 2 * time.Minute,
			EvalInterval:  15 * time.Second,
		},
	}
}

// LoadConfig reads a YAML file; an empty file is fine. ${VAR} references are expanded from the
// environment first, so secrets can stay out of the file. An empty path
// returns the defaults. LOGGINGCAMP_API_KEY, if set, is always added to the
// accepted keys.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return cfg, err
		}
		dec := yaml.NewDecoder(bytes.NewReader([]byte(os.ExpandEnv(string(raw)))))
		dec.KnownFields(true)
		if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
			return cfg, fmt.Errorf("config %s: %w", path, err)
		}
	}
	if k := os.Getenv("LOGGINGCAMP_API_KEY"); k != "" {
		cfg.APIKeys = append(cfg.APIKeys, k)
	}
	if strings.TrimSpace(cfg.LicenseKey) == "" {
		cfg.LicenseKey = os.Getenv("LOGGINGCAMP_LICENSE_KEY")
	}
	if cfg.UI.Username == "" {
		cfg.UI.Username = os.Getenv("LOGGINGCAMP_UI_USERNAME")
	}
	if cfg.UI.Password == "" {
		cfg.UI.Password = os.Getenv("LOGGINGCAMP_UI_PASSWORD")
	}
	if cfg.UI.Auth == "" {
		cfg.UI.Auth = "password"
	}
	def := DefaultConfig()
	if cfg.Listen == "" {
		cfg.Listen = def.Listen
	}
	if cfg.DB == "" {
		cfg.DB = def.DB
	}
	if cfg.Retention <= 0 {
		cfg.Retention = def.Retention
	}
	if cfg.Alerts.HostDownAfter <= 0 {
		cfg.Alerts.HostDownAfter = def.Alerts.HostDownAfter
	}
	if cfg.Alerts.EvalInterval <= 0 {
		cfg.Alerts.EvalInterval = def.Alerts.EvalInterval
	}
	hooks := cfg.Alerts.Webhooks[:0]
	for i, u := range cfg.Alerts.Webhooks {
		if u = strings.TrimSpace(u); u == "" {
			continue // an unset ${VAR}
		}
		if pu, err := url.Parse(u); err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			// Not quoted: the URL may hold a secret.
			return cfg, fmt.Errorf("alerts.webhooks: entry %d is not an http or https URL", i+1)
		}
		hooks = append(hooks, u)
	}
	cfg.Alerts.Webhooks = hooks
	for i := range cfg.Alerts.Rules {
		if r := &cfg.Alerts.Rules[i]; r.Logs != "" && r.Window <= 0 {
			r.Window = 5 * time.Minute
		}
	}
	if cfg.Logs.Retention <= 0 {
		cfg.Logs.Retention = cfg.Retention
	}
	switch cfg.Logs.Redact {
	case "", "on":
	case "off":
	default:
		return cfg, fmt.Errorf("logs.redact must be on or off, not %q", cfg.Logs.Redact)
	}
	if cfg.Logs.MaxSize != "" {
		n, err := parseSize(cfg.Logs.MaxSize)
		if err != nil {
			return cfg, fmt.Errorf("logs.max_size: %w", err)
		}
		cfg.Logs.MaxBytes = n
	}
	if cfg.Traces.Retention <= 0 {
		cfg.Traces.Retention = cfg.Logs.Retention
	}
	if cfg.Traces.MaxSize != "" {
		n, err := parseSize(cfg.Traces.MaxSize)
		if err != nil {
			return cfg, fmt.Errorf("traces.max_size: %w", err)
		}
		cfg.Traces.MaxBytes = n
	}
	return cfg, cfg.validate()
}

var sizeRe = regexp.MustCompile(`(?i)^\s*([0-9.]+)\s*([kmgt]i?b?|b)?\s*$`)

// parseSize reads sizes like "500MB", "20GB" or "1.5TiB".
func parseSize(s string) (int64, error) {
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("%q is not a size like 20GB", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%q is not a size like 20GB", s)
	}
	unit := strings.ToLower(m[2])
	if unit != "" && unit != "b" {
		base := 1000.0
		if strings.Contains(unit, "i") {
			base = 1024
		}
		n *= math.Pow(base, float64(strings.IndexByte("kmgt", unit[0])+1))
	}
	return int64(n), nil
}

func (c Config) validate() error {
	var keys []string
	for _, k := range c.APIKeys {
		if k = strings.TrimSpace(k); k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return errors.New("no API keys: set api_keys in the config file or LOGGINGCAMP_API_KEY")
	}
	if _, err := parseProxies(c.TrustedProxies); err != nil {
		return err
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return errors.New("tls_cert and tls_key go together: set both, or neither")
	}
	if p := c.Checks.Private; p != "" && p != "on" && p != "off" {
		return fmt.Errorf("checks.private: %q is not on or off", p)
	}
	switch c.UI.Auth {
	case "password":
		if c.UI.Username == "" || c.UI.Password == "" {
			return errors.New("ui: the dashboard needs a login. Set ui.username and ui.password, " +
				"or LOGGINGCAMP_UI_USERNAME and LOGGINGCAMP_UI_PASSWORD. " +
				"If a VPN or a login proxy already protects the server, set ui.auth: off instead")
		}
	case "off":
	default:
		return fmt.Errorf("ui.auth: %q is not password or off", c.UI.Auth)
	}
	seen := map[string]bool{}
	for i, r := range c.Alerts.Rules {
		if r.Name == "" || (r.Metric == "") == (r.Logs == "") {
			return fmt.Errorf("alert rule %d: needs a name, and either a metric or a logs search", i+1)
		}
		if seen[r.Name] {
			return fmt.Errorf("alert rule %q: duplicate name", r.Name)
		}
		seen[r.Name] = true
		if !r.validOp() {
			return fmt.Errorf("alert rule %q: op must be one of > >= < <= == !=", r.Name)
		}
	}
	return nil
}

func (r Rule) validOp() bool {
	switch r.Op {
	case ">", ">=", "<", "<=", "==", "!=":
		return true
	}
	return false
}
