package logparse

import (
	"bytes"
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Caps on the fields kept per line, so one chatty client can't bloat every
// row. Shallow fields are kept first.
const (
	MaxAttrs     = 100
	MaxAttrValue = 2048
	maxAttrKey   = 100
	// DroppedAttrs counts the fields left out when a line had too many.
	DroppedAttrs = "_dropped_fields"
)

// Entry is a log line split into its parts. Anything Analyze can't find is
// left empty.
type Entry struct {
	Message string
	Level   string
	Time    Stamp
	Attrs   map[string]string
}

// FieldAliases are the names apps commonly give the same thing, so a
// search for status:500 also finds status_code or http.status_code.
var FieldAliases = map[string][]string{
	"status": {"status", "status_code", "statusCode", "http_status", "http.status_code", "http.response.status_code", "res.statusCode", "response.status", "response.status_code"},
	"method": {"method", "http_method", "http.method", "http.request.method", "req.method", "request.method"},
	"path":   {"path", "uri", "url", "route", "http.target", "http.route", "url.path", "req.url", "request.uri", "request.path", "request.url"},
}

var (
	messageKeys = []string{"message", "msg", "@m", "@mt", "log", "event"}
	levelKeys   = []string{"level", "lvl", "severity", "level_name", "levelname", "loglevel", "log.level", "@l", "status"}
	timeKeys    = []string{"@timestamp", "timestamp", "time", "ts", "@t", "datetime", "date", "t", "asctime"}
	// Fields holding a stack trace read best as part of the message.
	stackKeys = []string{"exception", "stack", "stacktrace", "stack_trace", "exc_info", "backtrace", "trace", "error.stack", "err.stack", "exception.stacktrace"}
)

// Analyze breaks a line into message, level, time and fields. It reads
// JSON objects, logfmt, Monolog/Laravel lines with a JSON context, and
// access logs. Plain text keeps its message and gets a level and time if
// it shows them. now picks the year for timestamps written without one.
func Analyze(text string, now time.Time) Entry {
	e := Entry{Message: text}
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		if obj, ok := decodeObject(trimmed); ok {
			e.fromFields(obj)
			return e.finish()
		}
	}
	first, rest, _ := strings.Cut(text, "\n")
	if pairs, ok := parseLogfmt(first); ok {
		e.Message = ""
		e.fromFields(pairs)
		if rest != "" {
			e.Message = strings.TrimLeft(e.Message+"\n"+rest, "\n")
		}
		return e.finish()
	}
	e.Time, _ = LineTime(text, now)
	if !e.monolog() && !e.accessLog(first) {
		e.trailingJSON()
	}
	return e.finish()
}

// trailingJSON lifts a JSON object that ends a text line into fields:
// `Webhook received: {"event":"order.paid"}` keeps "Webhook received:" as
// the message. The object may start on its own line.
func (e *Entry) trailingJSON() {
	text := e.Message
	for i := strings.IndexByte(text, '{'); i >= 0; {
		if i > 0 && strings.ContainsRune(" \t\n:=", rune(text[i-1])) {
			if obj, ok := decodeObject(text[i:]); ok {
				e.Message = strings.TrimRight(text[:i], " \t\n")
				e.Attrs = map[string]string{}
				flatten("", obj, e.Attrs, 0)
				return
			}
		}
		j := strings.IndexByte(text[i+1:], '{')
		if j < 0 {
			return
		}
		i += j + 1
	}
}

// fromFields takes message, level and time from well-known keys of a
// structured line and keeps everything else as attributes.
func (e *Entry) fromFields(obj map[string]any) {
	attrs := map[string]string{}
	flatten("", obj, attrs, 0)
	e.Message = ""
	for _, k := range messageKeys {
		if v, ok := obj[k].(string); ok {
			e.Message = v
			delete(attrs, k)
			break
		}
	}
	// Docker's json-file driver wraps the app's own line, which may be
	// JSON in turn.
	if inner := strings.TrimSpace(e.Message); strings.HasPrefix(inner, "{") && strings.HasSuffix(inner, "}") {
		if obj2, ok := decodeObject(inner); ok {
			sub := Entry{}
			sub.fromFields(obj2)
			e.Message, e.Level, e.Time = sub.Message, sub.Level, sub.Time
			for k, v := range sub.Attrs {
				attrs[k] = v
			}
		}
	}
	for _, k := range levelKeys {
		v, ok := attrs[k]
		if !ok || e.Level != "" {
			continue
		}
		if lv := NormalizeLevel(v); lv != "" {
			e.Level = lv
		} else if n, err := strconv.Atoi(v); err == nil && k != "status" {
			e.Level = numericLevel(n)
		} else {
			continue
		}
		if k != "status" {
			delete(attrs, k)
		}
	}
	for _, k := range timeKeys {
		if v, ok := attrs[k]; ok && e.Time.IsZero() {
			if st, ok := TimeValue(v); ok {
				e.Time = st
				delete(attrs, k)
			}
		}
	}
	e.Attrs = attrs
}

var monologHead = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?)\] ([\w.-]+)\.([A-Z]+): `)

// monolog reads Laravel's "[2026-10-22 02:59:50] production.ERROR: text
// {context} {extra}". The context and extra JSON become fields.
func (e *Entry) monolog() bool {
	m := monologHead.FindStringSubmatchIndex(e.Message)
	if m == nil {
		return false
	}
	text := e.Message
	e.Level = NormalizeLevel(text[m[6]:m[7]])
	if e.Time.IsZero() {
		e.Time, _ = TimeValue(text[m[2]:m[3]])
	}
	body := text[m[1]:]
	for i := 0; i < len(body); i++ {
		if (body[i] != '{' && body[i] != '[') || (i > 0 && body[i-1] != ' ') {
			continue
		}
		ctx, ok := monologContext(body[i:])
		if !ok {
			continue
		}
		e.Message = strings.TrimRight(text[:m[1]]+body[:i], " ")
		e.Attrs = ctx
		break
	}
	return true
}

// monologContext reads " {context} {extra}" (or [] for an empty one) that
// ends a Monolog line. Laravel writes stack traces into the context with
// real line breaks, so it tries again with those escaped.
func monologContext(s string) (map[string]string, bool) {
	try := func(s string) (map[string]string, bool) {
		dec := json.NewDecoder(strings.NewReader(s))
		dec.UseNumber()
		var parts []map[string]any
		for {
			var v any
			if err := dec.Decode(&v); err == io.EOF && len(parts) > 0 {
				break
			} else if err != nil || len(parts) == 2 {
				return nil, false
			}
			switch x := v.(type) {
			case map[string]any:
				parts = append(parts, x)
			case []any:
				if len(x) > 0 {
					return nil, false
				}
				parts = append(parts, nil)
			default:
				return nil, false
			}
		}
		// The context wins over the extra when they share a key.
		attrs := map[string]string{}
		for i := len(parts) - 1; i >= 0; i-- {
			flatten("", parts[i], attrs, 0)
		}
		return attrs, true
	}
	if attrs, ok := try(s); ok {
		return attrs, true
	}
	if strings.Contains(s, "\n") {
		return try(strings.ReplaceAll(strings.ReplaceAll(s, "\r", ""), "\n", `\n`))
	}
	return nil, false
}

var accessLine = regexp.MustCompile(`^(\S+) \S+ (\S+) \[[^\]]+\] "([A-Z]+) (\S+)(?: HTTP/[\d.]+)?" (\d{3}) (\d+|-)(?: "((?:[^"\\]|\\.)*)" "((?:[^"\\]|\\.)*)")?(.*)$`)

// accessLog reads the nginx and Apache combined format into fields. The
// line itself stays the message, since it already reads well.
func (e *Entry) accessLog(line string) bool {
	m := accessLine.FindStringSubmatch(line)
	if m == nil {
		return false
	}
	a := map[string]string{"ip": m[1], "method": m[3], "status": m[5]}
	path, query, _ := strings.Cut(m[4], "?")
	a["path"] = path
	set := func(k, v string) {
		if v != "" && v != "-" {
			a[k] = v
		}
	}
	set("query", query)
	set("user", m[2])
	set("bytes", m[6])
	set("referer", m[7])
	set("user_agent", m[8])
	// Many setups append $request_time, or key=value timings.
	if tail := strings.TrimSpace(m[9]); tail != "" {
		if _, err := strconv.ParseFloat(tail, 64); err == nil {
			a["request_time"] = tail
		} else if pairs, ok := parsePairs(tail); ok {
			flatten("", pairs, a, 0)
		}
	}
	e.Attrs = a
	return true
}

// finish fills in what the parts imply: a level from the message or an
// HTTP status, a stack trace moved into the message, and the field caps.
func (e *Entry) finish() Entry {
	e.Message = LiftStack(e.Message, e.Attrs)
	if code := httpStatus(e.Attrs); code > 0 {
		switch {
		case code >= 500 && (e.Level == "" || e.Level == Info || e.Level == Debug):
			// A 500 is an error however the app chose to log it.
			e.Level = Error
		case e.Level == "" && code >= 400:
			e.Level = Warn
		case e.Level == "":
			e.Level = Info
		}
	}
	if e.Level == "" {
		e.Level = Level(e.Message)
	}
	e.Attrs = CapAttrs(e.Attrs)
	return *e
}

// LiftStack moves stack traces out of fields and onto the end of the
// message, where they can be read in full rather than cut at the field
// size limit.
func LiftStack(msg string, attrs map[string]string) string {
	for _, k := range stackKeys {
		if v, ok := attrs[k]; ok && strings.Contains(v, "\n") {
			msg = strings.TrimLeft(msg+"\n"+strings.TrimRight(v, "\n"), "\n")
			delete(attrs, k)
		}
	}
	return msg
}

func httpStatus(attrs map[string]string) int {
	for _, k := range FieldAliases["status"] {
		if n, err := strconv.Atoi(attrs[k]); err == nil && n >= 100 && n <= 599 {
			return n
		}
	}
	return 0
}

// decodeObject parses a JSON object, keeping numbers exactly as written.
func decodeObject(s string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil || dec.More() {
		return nil, false
	}
	return obj, true
}

// flatten turns nested objects into dotted keys: {"req":{"id":1}} becomes
// req.id=1. Arrays, and anything nested deeper than a few levels, are kept
// as compact JSON.
func flatten(prefix string, v any, out map[string]string, depth int) {
	switch x := v.(type) {
	case map[string]any:
		// An object keyed by IDs, such as {"120": {...}, "124": {...}}, is a
		// lookup table, not a record: as fields it would add a new name for
		// every ID. It stays whole, and searchable, under its own name.
		if prefix != "" && (depth >= 4 || keyedByID(x)) {
			out[prefix] = compactJSON(x)
			return
		}
		for k, val := range x {
			if prefix != "" {
				k = prefix + "." + k
			}
			flatten(k, val, out, depth+1)
		}
	case []any:
		out[prefix] = compactJSON(x)
	case string:
		out[prefix] = x
	case json.Number:
		out[prefix] = x.String()
	case bool:
		out[prefix] = strconv.FormatBool(x)
	case nil:
		// a null says nothing worth keeping
	default:
		out[prefix] = compactJSON(x)
	}
}

// keyedByID reports whether every key of m is an ID: a number, a UUID, or
// a long token with digits in it, such as a ULID. Short names with a
// digit, such as v1 or p95, are ordinary keys.
func keyedByID(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	for k := range m {
		long := len(k) >= 16 && strings.ContainsAny(k, "0123456789") && wordToken.MatchString(k)
		if !digitsOnly.MatchString(k) && !uuidKey.MatchString(k) && !long {
			return false
		}
	}
	return true
}

var (
	digitsOnly = regexp.MustCompile(`^\d+$`)
	uuidKey    = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	wordToken  = regexp.MustCompile(`^[\w-]+$`)
)

func compactJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimSpace(b.String())
}

// parseLogfmt reads level=info msg="request done" status=200. To avoid
// mistaking prose for fields, every word must be a pair, and one of them
// must be a level, message or time.
func parseLogfmt(line string) (map[string]any, bool) {
	if !strings.Contains(line, "=") {
		return nil, false
	}
	pairs, ok := parsePairs(line)
	if !ok || len(pairs) < 2 {
		return nil, false
	}
	for _, k := range []string{"level", "lvl", "msg", "message", "time", "ts", "t"} {
		if _, ok := pairs[k]; ok {
			return pairs, true
		}
	}
	return nil, false
}

func parsePairs(s string) (map[string]any, bool) {
	out := map[string]any{}
	for i := 0; i < len(s); {
		if s[i] == ' ' || s[i] == '\t' {
			i++
			continue
		}
		eq := strings.IndexByte(s[i:], '=')
		if eq <= 0 {
			return nil, false
		}
		key := s[i : i+eq]
		if !validKey(key) {
			return nil, false
		}
		i += eq + 1
		var val string
		if i < len(s) && s[i] == '"' {
			end := i + 1
			for end < len(s) && s[end] != '"' {
				if s[end] == '\\' {
					end++
				}
				end++
			}
			if end >= len(s) {
				return nil, false
			}
			raw := s[i : end+1]
			if v, err := strconv.Unquote(raw); err == nil {
				val = v
			} else {
				val = raw[1 : len(raw)-1]
			}
			i = end + 1
		} else {
			end := i
			for end < len(s) && s[end] != ' ' && s[end] != '\t' {
				end++
			}
			val = s[i:end]
			i = end
		}
		out[key] = val
	}
	return out, len(out) > 0
}

func validKey(k string) bool {
	for i, r := range k {
		ok := r == '_' || r == '.' || r == '-' || r == '@' || r == '/' ||
			(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (i > 0 && r >= '0' && r <= '9')
		if !ok {
			return false
		}
	}
	return k != "" && len(k) <= maxAttrKey
}

// CapAttrs keeps at most MaxAttrs fields of at most MaxAttrValue bytes
// each, preferring shallow ones, and notes how many it left out.
func CapAttrs(attrs map[string]string) map[string]string {
	if len(attrs) == 0 {
		return nil
	}
	dropped, _ := strconv.Atoi(attrs[DroppedAttrs])
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		switch t := strings.TrimSpace(k); {
		case k == DroppedAttrs:
		case t == "" || len(t) > maxAttrKey:
			dropped++
		default:
			keys = append(keys, k)
		}
	}
	if len(keys) > MaxAttrs {
		sort.Slice(keys, func(i, j int) bool {
			di, dj := strings.Count(keys[i], "."), strings.Count(keys[j], ".")
			if di != dj {
				return di < dj
			}
			return keys[i] < keys[j]
		})
		dropped += len(keys) - MaxAttrs
		keys = keys[:MaxAttrs]
	}
	out := make(map[string]string, len(keys)+1)
	for _, k := range keys {
		out[strings.TrimSpace(Sanitize(k))] = capValue(Sanitize(attrs[k]))
	}
	if dropped > 0 {
		out[DroppedAttrs] = strconv.Itoa(dropped)
	}
	return out
}

func capValue(v string) string {
	if len(v) <= MaxAttrValue {
		return v
	}
	cut := MaxAttrValue - len("…")
	for cut > 0 && !utf8.RuneStart(v[cut]) {
		cut--
	}
	return v[:cut] + "…"
}

// AliasesOf lists the field names a search for key also looks at.
func AliasesOf(key string) []string {
	if a, ok := FieldAliases[key]; ok {
		return a
	}
	return []string{key}
}
