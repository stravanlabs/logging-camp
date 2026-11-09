package logparse

import (
	"regexp"
	"strings"
)

// Redacted replaces a masked secret.
const Redacted = "[redacted]"

// Redactor masks secrets in log lines: values of fields whose names say
// they hold one (password, token, api_key and the like), and secrets that
// stand out in any text, such as bearer tokens, credentials in URLs, JWTs,
// private keys and card numbers. A nil Redactor masks nothing.
type Redactor struct {
	extra  map[string]bool // more field names to mask, normalized
	assign *regexp.Regexp  // password=..., token = ...
	colon  *regexp.Regexp  // password: ...
	quoted *regexp.Regexp  // "password": "...", 'password': '...'
}

// Field-name endings that mark a secret in free text.
const secretNames = `password|passwd|pwd|secret|token|api[_-]?key|apikey|secret[_-]?key|access[_-]?key|private[_-]?key|authorization|cookie|session[_-]?id|sessid|signature|sig`

// The names that still mark a secret when a colon follows, as in
// "password: hunter2". Weaker names, such as token, would also catch
// messages like "Invalid token: expired", so tokenColon handles those.
const colonNames = `password|passwd|pwd|secret|api[_-]?key|apikey|secret[_-]?key|access[_-]?key|private[_-]?key`

var (
	privateKey = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
	// The password runs to the last @ before the path, since passwords
	// can hold an @ of their own. The user name may be empty, as in
	// redis://:secret@cache.
	urlCreds   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/?#\s:@]*:)[^/?#\s]+@`)
	authScheme = regexp.MustCompile(`\b([Bb]earer|Basic) [A-Za-z0-9._~+/=-]{8,}`)
	header     = regexp.MustCompile(`(?im)^\s*((?:proxy-)?authorization|cookie|set-cookie|x-api-key|x-auth-token)\s*:\s*\S.*$`)
	jwt        = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	awsKeyID   = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	cardLike   = regexp.MustCompile(`\b\d(?:[ -]?\d){12,18}\b`)
	// Tokens whose shape gives them away with no field name in front:
	// GitHub, GitLab, Slack, Stripe, Google and AI provider keys.
	knownToken = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,}|glpat-[A-Za-z0-9_-]{20,}|xox[abposr]-[A-Za-z0-9-]{10,}|[sr]k_(?:live|test)_[A-Za-z0-9]{16,}|AIza[A-Za-z0-9_-]{30,}|sk-(?:ant|proj)-[A-Za-z0-9_-]{20,})`)
	slackHook  = regexp.MustCompile(`(hooks\.slack\.com/services/)[A-Za-z0-9/]+`)
	// A long value after a weaker name: "token: 9f8e7d6c5b4a39281706".
	tokenColon = regexp.MustCompile(`(?i)\b([\w.-]*(?:token|session[_-]?id|sessid|signature|cookie)[ \t]*:[ \t]*)([A-Za-z0-9._~+/=-]{16,})`)
	// Command-line flags: --password hunter2, -storepass changeit.
	flag = regexp.MustCompile(`(?i)((?:^|\s)--?[\w-]*(?:password|passwd|pass|secret|token|api-?key)[ \t]+)("(?:[^"\\]|\\.)*"|'[^']*'|[^\s\['"-]\S*)`)
	// MySQL takes the password stuck to -p: mysql -uroot -phunter2.
	mysqlPass = regexp.MustCompile(`(\s-p)([^\s\[]\S*)`)
)

// NewRedactor builds a Redactor that also masks fields named in extra,
// such as "email" or "phone".
func NewRedactor(extra []string) *Redactor {
	names := secretNames
	r := &Redactor{extra: map[string]bool{}}
	for _, k := range extra {
		if k = strings.TrimSpace(k); k != "" {
			r.extra[normKey(k)] = true
		}
	}
	names += extraNames(extra)
	// An already masked value is matched whole, so masking twice changes
	// nothing.
	value := `(\[redacted\]|"(?:[^"\\]|\\.)*"|'[^']*'|[^\s&,;"'}\]]+)`
	r.assign = regexp.MustCompile(`(?i)\b([\w.-]*(?:` + names + `)[ \t]*=[ \t]*)` + value)
	r.colon = regexp.MustCompile(`(?i)\b([\w.-]*(?:` + colonNames + extraNames(extra) + `)[ \t]*:[ \t]*)` + value)
	r.quoted = regexp.MustCompile(`(?i)((?:"[\w.-]*(?:` + names + `)"|'[\w.-]*(?:` + names + `)')\s*:\s*)(\[redacted\]|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s,}\]]+)`)
	return r
}

// extraNames turns extra field names into more pattern alternatives.
func extraNames(extra []string) string {
	var b strings.Builder
	for _, k := range extra {
		if k = strings.TrimSpace(k); k != "" {
			b.WriteString("|" + regexp.QuoteMeta(k))
		}
	}
	return b.String()
}

// Apply masks secrets in a message and its fields, changing attrs in place,
// and returns the masked message.
func (r *Redactor) Apply(msg string, attrs map[string]string) string {
	if r == nil {
		return msg
	}
	for k, v := range attrs {
		if r.SensitiveKey(k) {
			if v != "" {
				attrs[k] = Redacted
			}
		} else {
			attrs[k] = r.Text(v)
		}
	}
	return r.Text(msg)
}

// SensitiveKey reports whether a field name says it holds a secret. Only
// the last part of a dotted name counts: headers.authorization does,
// password_reset.sent_at doesn't.
func (r *Redactor) SensitiveKey(k string) bool {
	if r == nil {
		return false
	}
	last := k
	if i := strings.LastIndexByte(k, '.'); i >= 0 {
		last = k[i+1:]
	}
	n := normKey(last)
	if r.extra[n] || r.extra[normKey(k)] {
		return true
	}
	for _, s := range []string{"password", "passwd", "secret", "privatekey", "apikey"} {
		if strings.Contains(n, s) {
			return true
		}
	}
	for _, s := range []string{"token", "cookie", "sessionid", "sessid", "authorization", "accesskey", "secretkey", "signature"} {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	switch n {
	case "auth", "pass", "pwd", "sig", "session", "cvv", "cvc", "ssn", "cardnumber", "ccnumber", "creditcard":
		return true
	}
	return false
}

// normKey lowercases a name and drops separators: X-Api-Key is xapikey.
func normKey(k string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == '_' || r == ' ':
			return -1
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return r
	}, k)
}

// Text masks secrets in free text. Cheap checks run first, so lines with
// nothing to mask cost little.
func (r *Redactor) Text(s string) string {
	if r == nil || s == "" {
		return s
	}
	if strings.Contains(s, "PRIVATE KEY-----") {
		s = privateKey.ReplaceAllString(s, "[redacted private key]")
	}
	if strings.Contains(s, "://") && strings.Contains(s, "@") {
		s = urlCreds.ReplaceAllString(s, "${1}"+Redacted+"@")
	}
	if strings.Contains(s, "earer ") || strings.Contains(s, "Basic ") {
		s = authScheme.ReplaceAllString(s, "${1} "+Redacted)
	}
	if strings.Contains(s, "hooks.slack.com") {
		s = slackHook.ReplaceAllString(s, "${1}"+Redacted)
	}
	lower := strings.ToLower(s)
	if len(r.extra) > 0 || hasAny(lower, "pass", "pwd", "secret", "token", "key", "auth", "cookie", "sess", "sig") {
		if len(r.extra) > 0 || strings.ContainsAny(s, "=:") {
			s = header.ReplaceAllStringFunc(s, func(m string) string {
				i := strings.IndexByte(m, ':')
				return m[:i+1] + " " + Redacted
			})
			for _, re := range []*regexp.Regexp{r.assign, r.colon, tokenColon, r.quoted} {
				s = re.ReplaceAllStringFunc(s, func(m string) string { return maskValue(re, m) })
			}
		}
		if strings.HasPrefix(s, "-") || strings.Contains(s, " -") {
			s = flag.ReplaceAllStringFunc(s, func(m string) string { return maskValue(flag, m) })
		}
	}
	if strings.Contains(s, " -p") && strings.Contains(lower, "mysql") {
		s = mysqlPass.ReplaceAllString(s, "${1}"+Redacted)
	}
	if hasAny(s, "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "glpat-", "xox", "k_live_", "k_test_", "AIza", "sk-ant-", "sk-proj-") {
		s = knownToken.ReplaceAllString(s, Redacted)
	}
	if strings.Contains(s, "eyJ") {
		s = jwt.ReplaceAllString(s, Redacted)
	}
	if strings.Contains(s, "AKIA") || strings.Contains(s, "ASIA") {
		s = awsKeyID.ReplaceAllString(s, Redacted)
	}
	if longDigitRun(s) {
		s = cardLike.ReplaceAllStringFunc(s, func(m string) string {
			if isCard(m) {
				return "[redacted card]"
			}
			return m
		})
	}
	return s
}

// maskValue keeps the name and any quotes, and masks the value.
func maskValue(re *regexp.Regexp, m string) string {
	sub := re.FindStringSubmatch(m)
	if len(sub) < 3 || sub[2] == Redacted || sub[2] == `"`+Redacted+`"` {
		return m
	}
	v := sub[2]
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') {
		return sub[1] + v[:1] + Redacted + v[:1]
	}
	return sub[1] + Redacted
}

func hasAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// longDigitRun reports whether s has 13 or more digits close together,
// the least a card number needs.
func longDigitRun(s string) bool {
	n := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			if n++; n >= 13 {
				return true
			}
		case c == ' ' || c == '-':
		default:
			n = 0
		}
	}
	return false
}

// isCard checks a card number's length, issuer prefix and Luhn checksum,
// so order numbers and millisecond timestamps are left alone.
func isCard(s string) bool {
	digits := make([]byte, 0, 19)
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			digits = append(digits, s[i])
		}
	}
	n := len(digits)
	d := string(digits)
	prefix := func(lo, hi string) bool { return d[:len(lo)] >= lo && d[:len(hi)] <= hi }
	switch {
	case d[0] == '4' && (n == 13 || n == 16 || n == 19): // Visa
	case n == 16 && (prefix("51", "55") || prefix("2221", "2720")): // Mastercard
	case n == 15 && (strings.HasPrefix(d, "34") || strings.HasPrefix(d, "37")): // Amex
	case n >= 16 && (strings.HasPrefix(d, "6011") || strings.HasPrefix(d, "65") || prefix("644", "649")): // Discover
	default:
		return false
	}
	sum := 0
	for i := 0; i < n; i++ {
		v := int(digits[n-1-i] - '0')
		if i%2 == 1 {
			if v *= 2; v > 9 {
				v -= 9
			}
		}
		sum += v
	}
	return sum%10 == 0
}
