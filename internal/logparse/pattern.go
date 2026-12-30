package logparse

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Pattern reduces a line to its shape, so lines that differ only in
// numbers, IDs, times and addresses group together. "user 42 logged in from
// 10.0.0.7" and "user 7 logged in from 10.0.0.9" both become "user <num>
// logged in from <ip>". Only the first line of the message counts, so stack
// traces group by their error. Access log lines become their method, path
// and status class, such as `<ip> "GET /api/offers/<num>" 2xx`, and so do
// lines whose fields describe a request (see withRequest).
func Pattern(msg string, attrs map[string]string) string {
	first, _, _ := strings.Cut(msg, "\n")
	first = cut(strings.TrimSpace(first), 400)
	if m := accessLine.FindStringSubmatch(first); m != nil {
		path, _, _ := strings.Cut(m[4], "?")
		return fmt.Sprintf(`<ip> "%s %s" %cxx`, m[3], maskTokens(path), m[5][0])
	}
	s := first
	for _, r := range patternMasks {
		s = r.re.ReplaceAllString(s, r.with)
	}
	s = quotedWord.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(m, ":") {
			return m // a key, as in {"id": 42}
		}
		return m[:1] + "<*>" + m[:1]
	})
	s = maskTokens(s)
	s = strings.Join(strings.Fields(s), " ")
	return withRequest(cut(s, 300), attrs)
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// Fields that describe an HTTP request, as apps, frameworks and
// OpenTelemetry name them, best first: a route such as /offers/{id} groups
// better than the path it matched. Laravel's JSON logs put them under
// "context.", which is looked at too.
var (
	methodKeys = []string{"method", "http.method", "http.request.method", "request.method", "request_method", "req.method", "http_method", "httpMethod"}
	pathKeys   = []string{"route", "http.route", "request.route", "path", "url.path", "http.target", "request.path", "request_path", "req.path",
		"uri", "request_uri", "request.uri", "url", "url.full", "http.url", "request.url", "req.url"}
	statusKeys = []string{"status", "status_code", "statusCode", "http.status_code", "http.response.status_code",
		"response.status", "response.status_code", "res.statusCode", "res.status", "http.status"}
	httpMethods = map[string]bool{"GET": true, "HEAD": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "OPTIONS": true, "CONNECT": true, "TRACE": true}
)

// withRequest adds a line's request to its pattern, so structured request
// logs split like access logs: "request completed" with method, path and
// status fields becomes `request completed "GET /api/offers/<num>" 5xx`.
// A line counts as a request only with an HTTP method or status, so a
// field such as path=/etc/app.yaml on its own is left out.
func withRequest(s string, attrs map[string]string) string {
	if len(attrs) == 0 {
		return s
	}
	field := func(keys []string, ok func(string) bool) string {
		for _, k := range keys {
			for _, v := range [...]string{attrs[k], attrs["context."+k]} {
				if v != "" && ok(v) {
					return v
				}
			}
		}
		return ""
	}
	method := strings.ToUpper(field(methodKeys, func(v string) bool { return httpMethods[strings.ToUpper(v)] }))
	class := field(statusKeys, func(v string) bool {
		return len(v) == 3 && v[0] >= '1' && v[0] <= '5' && strings.Trim(v, "0123456789") == ""
	})
	if method == "" && class == "" {
		return s
	}
	if class != "" {
		class = class[:1] + "xx"
	}
	path := requestPath(field(pathKeys, func(v string) bool { return requestPath(v) != "" }))
	var req []string
	// A message such as "GET /offers/7 200" names its request already.
	if path != "" && !strings.Contains(s, path) {
		if method != "" {
			path = method + " " + path
		}
		req = append(req, `"`+path+`"`)
	}
	if class != "" {
		req = append(req, class)
	}
	return strings.TrimSpace(s + " " + strings.Join(req, " "))
}

// requestPath reads a path or URL as its path alone, with numbers and IDs
// masked, or "" when v isn't one. Laravel writes paths without the leading
// slash, as in api/orders; a word with no slash, such as a route name like
// orders.index, isn't taken for one.
func requestPath(v string) string {
	if _, rest, ok := strings.Cut(v, "://"); ok {
		i := strings.IndexByte(rest, '/')
		if i < 0 {
			return "/"
		}
		v = rest[i:]
	}
	if !strings.HasPrefix(v, "/") {
		if !strings.Contains(v, "/") || strings.ContainsAny(v, " \t") {
			return ""
		}
		v = "/" + v
	}
	v, _, _ = strings.Cut(v, "?")
	v, _, _ = strings.Cut(v, "#")
	return maskTokens(cut(v, 120))
}

// PatternVersion numbers the grouping rules. Raise it whenever a change to
// Pattern makes lines already stored group differently: saved searches
// and pins name patterns by ID, and the server moves them to the new IDs
// when it starts on a new version.
const PatternVersion = 1

// PatternID names a pattern in a few bytes, the same on every day and every
// server. It is never 0, which marks a line not yet grouped.
func PatternID(pattern string) uint32 {
	h := fnv.New32a()
	h.Write([]byte(pattern))
	if id := h.Sum32(); id != 0 {
		return id
	}
	return 1
}

// patternMasks replace the shapes that span punctuation, before single
// tokens are looked at. Order matters: times before IPs and numbers.
var patternMasks = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:[.,]\d+)?)?(?:Z|[+-]\d{2}:?\d{2}\b)?)?|\d{2}/[A-Za-z]{3}/\d{4}:\d{2}:\d{2}:\d{2}(?: [+-]\d{4})?|\b[A-Z][a-z]{2} [ \d]\d \d{2}:\d{2}:\d{2}\b|\b\d{1,2}:\d{2}:\d{2}(?:[.,]\d+)?\b`), "<time>"},
	{regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`), "<id>"},
	{regexp.MustCompile(`\b[\w.+-]+@[\w-]+(?:\.[\w-]+)+\b`), "<email>"},
	{regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}(?::\d{1,5})?\b|\b(?:[0-9a-fA-F]{1,4}:){3,7}[0-9a-fA-F]{1,4}\b`), "<ip>"},
	// A query string after a path: /search?q=shoes&page=2
	{regexp.MustCompile(`([\w/])\?[\w%.~+-]+=[^\s"']*`), "$1?<*>"},
	// key=value and "key": value keep the key and mask the value.
	{regexp.MustCompile(`\b([\w.-]+)=(?:"(?:[^"\\]|\\.)*"|'[^']*'|\[[^\]\s]*\]|[^\s,;&)\]}]+)`), "$1=<*>"},
	{regexp.MustCompile(`("[\w.-]+"\s*:\s*)(?:"(?:[^"\\]|\\.)*"|-?[\d.]+(?:[eE][+-]?\d+)?|true|false|null)`), "$1<*>"},
}

// A short quoted word is usually a name or value, as in user "bob" not
// found. One followed by a colon is a key and stays.
var quotedWord = regexp.MustCompile(`"[^"\s<>]{1,80}"(?:\s*:)?|'[^'\s<>]{1,80}'(?:\s*:)?`)

var (
	patternToken = regexp.MustCompile(`[\w.\-]+`)
	numberToken  = regexp.MustCompile(`^[+-]?\d+(?:[.,]\d+)*$`)
	unitToken    = regexp.MustCompile(`^(\d+(?:\.\d+)?)((?i:ms|us|µs|ns|s|m|h|d|b|kb|mb|gb|tb|kib|mib|gib|k|x|px))$`)
	// Names with a short number on the end, such as v1, h2, ipv4 and utf8.
	nameWithNumber = regexp.MustCompile(`^[A-Za-z][A-Za-z_-]*\d{1,2}$`)
)

// maskTokens replaces words that hold digits: numbers become <num>, and
// mixes of letters and digits, such as req_8f2a or c-30906, become <id>.
func maskTokens(s string) string {
	return patternToken.ReplaceAllStringFunc(s, func(t string) string {
		if !strings.ContainsAny(t, "0123456789") {
			return t
		}
		if core := strings.Trim(t, ".-"); core != t {
			// Keep the dots and dashes around a token, as in "took 5s."
			i := strings.Index(t, core)
			return t[:i] + maskTokens(core) + t[i+len(core):]
		}
		switch {
		case numberToken.MatchString(t):
			return "<num>"
		case unitToken.MatchString(t):
			return "<num>" + unitToken.FindStringSubmatch(t)[2]
		case nameWithNumber.MatchString(t):
			return t
		}
		return "<id>"
	})
}
