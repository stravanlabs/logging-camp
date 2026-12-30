// Package logparse holds the log-line rules the agent and server share:
// cleaning messages, guessing levels, spotting where a multi-line entry
// starts, and reading the kubelet's pod log format.
package logparse

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxMessage caps one entry. Longer ones are cut, so a runaway stack trace
// can't fill a batch on its own.
const MaxMessage = 64 << 10

const truncated = " …[truncated]"

// Levels, from worst to least interesting. "" means the level is unknown.
const (
	Error = "error"
	Warn  = "warn"
	Info  = "info"
	Debug = "debug"
)

var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

// Clean makes a message safe to store and show: valid UTF-8, no terminal
// color codes or other control characters except tab and newline, no
// trailing whitespace, and at most MaxMessage bytes.
func Clean(msg string) string { return Truncate(Sanitize(msg)) }

// Sanitize is Clean without the length limit, for text that is parsed
// before it is cut down.
func Sanitize(msg string) string {
	if !utf8.ValidString(msg) {
		msg = strings.ToValidUTF8(msg, "�")
	}
	if strings.IndexByte(msg, 0x1b) >= 0 {
		msg = ansi.ReplaceAllString(msg, "")
	}
	if hasControl(msg) {
		msg = strings.Map(func(r rune) rune {
			if r == '\t' || r == '\n' {
				return r
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, msg)
	}
	return strings.TrimRight(msg, " \t\r\n")
}

// Truncate cuts a message to MaxMessage bytes and marks the cut.
func Truncate(msg string) string {
	if len(msg) > MaxMessage {
		cut := MaxMessage - len(truncated)
		for cut > 0 && !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + truncated
	}
	return msg
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; (c < 0x20 && c != '\t' && c != '\n') || c == 0x7f {
			return true
		}
	}
	return false
}

// NormalizeLevel maps the many spellings of a level onto the four Logging Camp
// uses. Unknown names return "".
func NormalizeLevel(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "error", "err", "e", "fatal", "f", "panic", "crit", "critical", "alert", "emerg", "emergency", "severe":
		return Error
	case "warn", "warning", "w":
		return Warn
	case "info", "i", "information", "informational", "notice", "note", "log":
		return Info
	case "debug", "d", "dbg", "trace", "verbose", "fine":
		return Debug
	}
	return ""
}

// PriorityLevel maps a syslog/journald priority (0 = emergency, 7 = debug).
func PriorityLevel(p int) string {
	switch {
	case p < 0:
		return ""
	case p <= 3:
		return Error
	case p == 4:
		return Warn
	case p <= 6:
		return Info
	}
	return Debug
}

var (
	jsonLevel    = regexp.MustCompile(`"(?:level_name|levelname|severity|level|lvl|loglevel|log\.level)"\s*:\s*"([A-Za-z]+)"`)
	jsonLevelNum = regexp.MustCompile(`"level"\s*:\s*(\d{1,3})\b`)
	kvLevel      = regexp.MustCompile(`(?:^|\s)(?:level|lvl|severity)=["']?([A-Za-z]+)`)
	klogLevel    = regexp.MustCompile(`^([IWEF])\d{4} \d{2}:\d{2}:\d{2}`)
	bracketLevel = regexp.MustCompile(`(?i)\[(emerg|emergency|alert|crit|critical|fatal|error|err|warn|warning|notice|note|info|debug|trace)\]`)
	errorPhrase  = regexp.MustCompile(`PHP (?:Fatal|Parse) error|Uncaught |^panic: |Traceback \(most recent call last\)`)
	warnPhrase   = regexp.MustCompile(`PHP (?:Warning|Deprecated|Notice)`)
	levelWord    = regexp.MustCompile(`\b(EMERGENCY|ALERT|CRITICAL|CRIT|FATAL|PANIC|SEVERE|ERROR|ERR|WARNING|WARN|NOTICE|INFO|DEBUG|TRACE)\b`)
	accessStatus = regexp.MustCompile(`" ([1-5]\d\d) (?:\d+|-)(?: |$)`)
)

// Level guesses an entry's level from its text. It knows JSON and logfmt
// level fields, Monolog/Laravel, nginx, PHP-FPM, klog, Python and Go
// tracebacks, and access logs (5xx is an error, 4xx a warning). It returns
// "" when nothing matches.
func Level(msg string) string {
	first := msg
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	if strings.HasPrefix(first, "{") {
		head := first[:min(len(first), 4096)]
		if m := jsonLevel.FindStringSubmatch(head); m != nil {
			if lv := NormalizeLevel(m[1]); lv != "" {
				return lv
			}
		}
		if m := jsonLevelNum.FindStringSubmatch(head); m != nil {
			n, _ := strconv.Atoi(m[1])
			return numericLevel(n)
		}
	}
	head := first[:min(len(first), 256)]
	if m := kvLevel.FindStringSubmatch(head); m != nil {
		if lv := NormalizeLevel(m[1]); lv != "" {
			return lv
		}
	}
	if m := klogLevel.FindStringSubmatch(head); m != nil {
		return NormalizeLevel(m[1])
	}
	if m := bracketLevel.FindStringSubmatch(head); m != nil {
		return NormalizeLevel(m[1])
	}
	if errorPhrase.MatchString(msg[:min(len(msg), 2048)]) {
		return Error
	}
	if warnPhrase.MatchString(head) {
		return Warn
	}
	if m := levelWord.FindStringSubmatch(head); m != nil {
		return NormalizeLevel(m[1])
	}
	if m := accessStatus.FindStringSubmatch(first[:min(len(first), 2048)]); m != nil {
		switch m[1][0] {
		case '5':
			return Error
		case '4':
			return Warn
		}
		return Info
	}
	return ""
}

// numericLevel reads Monolog (100-600) and pino/bunyan (10-60) numbers.
func numericLevel(n int) string {
	if n >= 100 {
		switch {
		case n >= 400:
			return Error
		case n >= 300:
			return Warn
		case n >= 200:
			return Info
		}
		return Debug
	}
	switch {
	case n >= 50:
		return Error
	case n >= 40:
		return Warn
	case n >= 30:
		return Info
	}
	return Debug
}

var (
	entryStart   = regexp.MustCompile(`^\[?(?:\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}|\d{2}[-/][A-Za-z]{3}[-/]\d{4}[ :]\d{2}:\d{2}|[A-Z][a-z]{2} [ \d]\d \d{2}:\d{2}:\d{2}|[IWEF]\d{4} \d{2}:\d{2}:\d{2}|(?:EMERGENCY|ALERT|CRITICAL|FATAL|ERROR|WARNING|WARN|NOTICE|INFO|DEBUG|TRACE)\b)|^\{|^(?:time|ts)=`)
	continuation = regexp.MustCompile(`^(?:[ \t]|#\d+ |\[stacktrace\]|\[previous exception\]|Stack trace:|Caused by[: ]|Traceback |During handling of the above exception|The above exception was|goroutine \d+ \[|[\w.$]+(?:Error|Exception|Exit|Interrupt)(?::|$)|["'}\])]+[,;]?$)`)
)

// Continues reports whether a line belongs to the entry above it: an
// indented line, a PHP/Python/Java/Go stack trace line, or the closing
// bracket of a wrapped message. A line that opens with a timestamp, a level
// or a JSON object always starts a new entry.
func Continues(line string) bool {
	return !entryStart.MatchString(line) && continuation.MatchString(line)
}

// ContinuesAfter is Continues, knowing the line before. It also joins a
// pretty-printed JSON block to the label that introduces it:
// "Webhook payload:" followed by "{".
func ContinuesAfter(prev, line string) bool {
	if line == "{" || line == "[" {
		return strings.HasSuffix(strings.TrimRight(prev, " \t"), ":")
	}
	return Continues(line)
}

// CRI is one line of a kubelet pod log:
// "2026-10-21T12:00:00.123456789Z stdout F message".
type CRI struct {
	Time    time.Time
	Stream  string
	Partial bool // the runtime split a long line; the rest follows
	Message string
}

// ParseCRI reads one pod log line. ok is false when the line isn't in
// that format.
func ParseCRI(line string) (c CRI, ok bool) {
	ts, rest, ok1 := strings.Cut(line, " ")
	stream, rest, ok2 := strings.Cut(rest, " ")
	tag, msg, ok3 := strings.Cut(rest, " ")
	if !ok3 && ok2 && rest != "" {
		// An empty message has no trailing space: "<ts> stdout F".
		tag, msg, ok3 = rest, "", true
	}
	if !ok1 || !ok2 || !ok3 || (stream != "stdout" && stream != "stderr") || tag == "" {
		return c, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return c, false
	}
	return CRI{Time: t, Stream: stream, Partial: tag[0] == 'P', Message: msg}, true
}

// Millis converts a timestamp in seconds, milliseconds, microseconds or
// nanoseconds to milliseconds, telling them apart by size.
func Millis(ts int64) int64 {
	switch {
	case ts <= 0:
		return 0
	case ts < 1e11:
		return ts * 1000
	case ts < 1e14:
		return ts
	case ts < 1e17:
		return ts / 1000
	}
	return ts / 1e6
}
