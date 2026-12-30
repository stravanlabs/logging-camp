// Package agent collects host metrics and logs and ships them to an
// Logging Camp server.
package agent

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/stravanlabs/logging-camp/internal/model"
)

type Config struct {
	Server   string // base URL, e.g. https://loggingcamp.internal
	APIKey   string
	Interval time.Duration
	Root     string // host filesystem root, "/" unless containerised
	Host     string // overrides the detected hostname
	Tags     map[string]string
	Version  string
	// MaxBuffer caps how many points are held while the server is
	// unreachable. Oldest points are dropped first.
	MaxBuffer int
	// Print writes one batch to Out as JSON and exits, without sending.
	Print bool
	Out   io.Writer

	// Logs lists file globs to tail, as paths on the host.
	Logs []string
	// Journal and PodLogs are "auto", "on" or "off". Auto reads the
	// systemd journal when journalctl is installed, and pod logs when
	// /var/log/pods exists (a Kubernetes node).
	Journal string
	PodLogs string
	// StateDir is where log positions are saved across restarts.
	StateDir string
	// Redact masks secrets in log lines before they're sent: "on" (the
	// default) or "off". RedactKeys adds field names to mask, such as email.
	Redact     string
	RedactKeys []string
}

const sendChunk = 5000

// refusedWait is how long to wait before asking again after the server's
// host limit turned this machine away.
var refusedWait = time.Minute

func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	if cfg.Interval <= 0 {
		cfg.Interval = 10 * time.Second
	}
	if cfg.MaxBuffer <= 0 {
		cfg.MaxBuffer = 200_000
	}
	col := NewCollector(cfg.Root)
	host := cfg.Host
	if host == "" {
		host = col.Hostname()
	}
	if !cfg.Print && cfg.Server == "" {
		return fmt.Errorf("agent: --server is required")
	}

	client := &http.Client{Timeout: 15 * time.Second}
	var buf []model.Point
	failing := false
	var refusedUntil time.Time // zero unless the host limit turned us away

	// Prime the rate counters so the first real batch has throughput numbers.
	col.Collect(time.Now())
	log.Info("agent started", "host", host, "server", cfg.Server, "interval", cfg.Interval, "root", col.Root)

	var logs *logShipper
	if !cfg.Print {
		logs = newLogShipper(cfg, host, client, log)
	}
	if logs != nil {
		log.Info("shipping logs", logs.describe()...)
		done := make(chan struct{})
		go func() { logs.run(ctx); close(done) }()
		// Wait for the shipper to save its positions before exiting.
		defer func() { <-done }()
	}

	tick := time.NewTicker(cfg.Interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			buf = append(buf, col.Collect(now)...)
			if logs != nil {
				buf = append(buf, logs.points(now)...)
			}
			if over := len(buf) - cfg.MaxBuffer; over > 0 {
				buf = buf[over:]
			}
			meta := col.Meta(cfg.Version)

			if cfg.Print {
				enc := json.NewEncoder(cfg.Out)
				enc.SetIndent("", "  ")
				return enc.Encode(model.Payload{Host: host, Tags: cfg.Tags, Meta: meta, Points: buf})
			}

			if now.Before(refusedUntil) {
				buf = nil
				continue
			}
			for len(buf) > 0 {
				n := min(len(buf), sendChunk)
				err := post(ctx, client, cfg, "/api/v1/ingest", model.Payload{Host: host, Tags: cfg.Tags, Meta: meta, Points: buf[:n]})
				var rej *rejected
				if errors.As(err, &rej) {
					// Retrying a payload the server refuses would block every
					// newer point behind it, so drop it and move on.
					log.Error("server rejected batch, dropping it", "points", n, "err", err)
					buf = buf[n:]
					continue
				}
				var limit *hostLimit
				if errors.As(err, &limit) {
					if refusedUntil.IsZero() {
						log.Error("this host isn't being monitored: the server has reached its host limit. Trying again every minute", "err", err)
					}
					refusedUntil = now.Add(refusedWait)
					buf = nil
					break
				}
				if err != nil {
					if !failing {
						log.Warn("send failed, buffering", "err", err)
					}
					failing = true
					break
				}
				if failing {
					log.Info("server reachable again", "flushed", n)
				}
				failing = false
				if !refusedUntil.IsZero() {
					log.Info("the server now accepts this host")
					refusedUntil = time.Time{}
				}
				buf = buf[n:]
			}
		}
	}
}

// post sends v to the server as gzipped JSON.
func post(ctx context.Context, client *http.Client, cfg Config, path string, v any) error {
	var body bytes.Buffer
	zw := gzip.NewWriter(&body)
	if err := json.NewEncoder(zw).Encode(v); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	url := strings.TrimRight(cfg.Server, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("User-Agent", "loggingcamp-agent/"+cfg.Version)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		err := fmt.Errorf("server returned %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		if resp.StatusCode == http.StatusPaymentRequired {
			return &hostLimit{err}
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusRequestEntityTooLarge {
			return &rejected{err}
		}
		return err
	}
	return nil
}

// rejected means the server understood the request and refused its
// content; sending the same batch again won't help.
type rejected struct{ error }

// hostLimit means the server already monitors as many hosts as it may
// without a license key, and this isn't one of them.
type hostLimit struct{ error }
