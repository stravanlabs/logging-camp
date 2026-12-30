// Package model holds the wire types shared by the agent and the server.
package model

import (
	"sort"
	"strings"
)

// Payload is one batch of points sent to POST /api/v1/ingest.
type Payload struct {
	Host   string            `json:"host"`
	Tags   map[string]string `json:"tags,omitempty"`
	Meta   *HostMeta         `json:"meta,omitempty"`
	Points []Point           `json:"points"`
}

// Point is a single gauge sample. Ts is unix seconds; zero means "now".
type Point struct {
	Metric string            `json:"metric"`
	Ts     int64             `json:"ts,omitempty"`
	Value  float64           `json:"value"`
	Tags   map[string]string `json:"tags,omitempty"`
}

// HostMeta describes the machine an agent runs on.
type HostMeta struct {
	OS            string `json:"os,omitempty"`
	Kernel        string `json:"kernel,omitempty"`
	Arch          string `json:"arch,omitempty"`
	CPUs          int    `json:"cpus,omitempty"`
	UptimeSeconds int64  `json:"uptime_seconds,omitempty"`
	AgentVersion  string `json:"agent_version,omitempty"`
}

// FormatTags renders tags as a stable "k=v,k=v" string so the same tag set
// always maps to the same series.
func FormatTags(tags map[string]string) string {
	if len(tags) == 0 {
		return ""
	}
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(tags[k])
	}
	return b.String()
}

// ParseTags is the inverse of FormatTags. Malformed pairs are skipped.
func ParseTags(s string) map[string]string {
	tags := map[string]string{}
	for _, pair := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(pair), "=")
		if !ok || k == "" {
			continue
		}
		tags[k] = v
	}
	return tags
}

// LogPayload is one batch of log lines sent to POST /api/v1/logs. Tags
// apply to every line; a line's own tags win on conflict.
type LogPayload struct {
	Host  string            `json:"host"`
	Tags  map[string]string `json:"tags,omitempty"`
	Lines []LogLine         `json:"lines"`
}

// LogLine is one log entry. A multi-line entry, such as a stack trace, is
// one LogLine with newlines in Message.
//
// Ts may be unix seconds, milliseconds, microseconds or nanoseconds; the
// server tells them apart by size. Zero means "now".
type LogLine struct {
	Ts      int64  `json:"ts,omitempty"`
	Source  string `json:"source,omitempty"`
	Level   string `json:"level,omitempty"`
	Message string `json:"message"`
	// Tags identify where the line came from (service, pod, file). Keep
	// them few and stable: every distinct tag set is a separate stream.
	Tags map[string]string `json:"tags,omitempty"`
	// Attrs are per-line fields such as a request or trace ID. They are
	// searchable and shown with the line, but don't split streams.
	Attrs map[string]string `json:"attrs,omitempty"`
}

// tagValueReplacer neutralises the characters FormatTags uses as separators,
// plus the ones Slack treats as markup in alert messages.
var tagValueReplacer = strings.NewReplacer(",", "_", "=", "_", "<", "_", ">", "_", "&", "_", "\n", "_", "\r", "_", "\t", "_")

// CleanTags rejects tag sets with bad keys and makes values safe to store.
func CleanTags(tags map[string]string) (map[string]string, bool) {
	if len(tags) == 0 {
		return nil, true
	}
	if len(tags) > 20 {
		return nil, false
	}
	out := make(map[string]string, len(tags))
	for k, v := range tags {
		if !ValidName(k) || len(v) > 200 {
			return nil, false
		}
		out[k] = tagValueReplacer.Replace(v)
	}
	return out, true
}

// ValidName reports whether n is usable as a host, metric or tag name.
func ValidName(n string) bool {
	if n == "" || len(n) > 200 {
		return false
	}
	for _, r := range n {
		ok := r == '.' || r == '_' || r == '-' || r == '/' || r == ':' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// Span is one timed operation in a trace, such as a request a service
// handled or a database query it made. IDs are lowercase hex.
type Span struct {
	TraceID  string `json:"trace_id"`
	SpanID   string `json:"span_id"`
	ParentID string `json:"parent_id,omitempty"`
	Service  string `json:"service"`
	Host     string `json:"host,omitempty"`
	Name     string `json:"name"`
	// Kind is server, client, producer, consumer or internal.
	Kind     string `json:"kind"`
	Start    int64  `json:"start"`    // unix microseconds
	Duration int64  `json:"duration"` // microseconds
	Error    bool   `json:"error,omitempty"`
	Status   string `json:"status,omitempty"` // the error's message
	// Attrs hold the span's and its resource's attributes, flattened.
	Attrs  map[string]string `json:"attrs,omitempty"`
	Events []SpanEvent       `json:"events,omitempty"`
}

// SpanEvent is something that happened during a span, such as an
// exception.
type SpanEvent struct {
	Time  int64             `json:"time"` // unix microseconds
	Name  string            `json:"name"`
	Attrs map[string]string `json:"attrs,omitempty"`
}
