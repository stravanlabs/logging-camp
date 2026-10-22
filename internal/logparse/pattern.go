package logparse

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Pattern reduces a message to its shape, so lines that differ only in
// numbers, IDs, times and addresses group together. "user 42 logged in from
// 10.0.0.7" and "user 7 logged in from 10.0.0.9" both become "user <num>
// logged in from <ip>". Only the first line counts, so stack traces group
// by their error. Access log lines become their method, path and status
// class, such as `<ip> "GET /api/offers/<num>" 2xx`.
func Pattern(msg string) string {
	first, _, _ := strings.Cut(msg, "\n")
	first = strings.TrimSpace(first)
	if len(first) > 400 {
		first = first[:400]
		for !utf8.ValidString(first) {
			first = first[:len(first)-1]
		}
	}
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
	if len(s) > 300 {
		s = s[:300]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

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
