package logparse

import (
	"strings"
	"testing"
)

func TestLevel(t *testing.T) {
	cases := map[string]string{
		`[2026-10-21 12:00:00] production.ERROR: SQLSTATE[23000]: Integrity constraint violation`: Error,
		`[2026-10-21 12:00:00] local.DEBUG: cache miss`:                                           Debug,
		`2026/10/21 12:00:00 [error] 812#812: *1 connect() failed (111: Connection refused)`:      Error,
		`2026/10/21 12:00:00 [warn] 812#812: an upstream response is buffered`:                    Warn,
		`[21-Oct-2026 12:00:00] WARNING: [pool www] server reached pm.max_children`:               Warn,
		`{"time":"2026-10-21T12:00:00Z","level":"warning","msg":"slow query"}`:                    Warn,
		`{"message":"Order placed","level":200,"level_name":"INFO","channel":"app"}`:              Info,
		`{"level":50,"msg":"boom"}`:                                                          Error,
		`time=2026-10-21T12:00:00Z level=ERROR msg="dial tcp: i/o timeout"`:                  Error,
		`E1021 12:00:00.123456       1 reflector.go:138] failed to list`:                     Error,
		`I1021 12:00:00.123456       1 leaderelection.go:250] attempting to acquire lease`:   Info,
		"2026-10-21 12:00:00,123 ERROR app: boom\nTraceback (most recent call last):":        Error,
		"Traceback (most recent call last):\n  File \"x.py\", line 1":                        Error,
		`PHP Fatal error:  Uncaught Error: Call to undefined function foo()`:                 Error,
		`PHP Warning:  Undefined variable $x in /var/www/a.php on line 3`:                    Warn,
		`10.0.0.1 - - [21/Oct/2026:12:00:00 +0000] "GET /api HTTP/1.1" 502 157 "-" "curl/8"`: Error,
		`10.0.0.1 - - [21/Oct/2026:12:00:00 +0000] "GET /nope HTTP/1.1" 404 0 "-" "curl/8"`:  Warn,
		`10.0.0.1 - - [21/Oct/2026:12:00:00 +0000] "GET / HTTP/1.1" 200 5120 "-" "curl/8"`:   Info,
		`Started Daily apt download activities.`:                                             "",
		`ERR_CONNECTION_REFUSED while fetching`:                                              "",
	}
	for msg, want := range cases {
		if got := Level(msg); got != want {
			t.Errorf("Level(%q) = %q, want %q", msg, got, want)
		}
	}
}

func TestContinues(t *testing.T) {
	cont := []string{
		"[stacktrace]",
		"#0 /var/www/app/Http/Kernel.php(10): handle()",
		"  File \"x.py\", line 3, in main",
		"ValueError: invalid literal for int() with base 10: 'x'",
		"\tat com.example.Main.run(Main.java:10)",
		"Caused by: java.io.IOException: closed",
		"java.lang.IllegalStateException: boom",
		"goroutine 1 [running]:",
		`"}`,
		"Traceback (most recent call last):",
	}
	for _, l := range cont {
		if !Continues(l) {
			t.Errorf("Continues(%q) = false", l)
		}
	}
	starts := []string{
		"[2026-10-21 12:00:00] production.ERROR: boom",
		"2026-10-21T12:00:00.123Z info ready",
		"2026/10/21 12:00:00 [error] 1#1: x",
		"[21-Oct-2026 12:00:00] NOTICE: fpm is running",
		"Oct 21 12:00:00 web-1 sshd[1]: Accepted",
		"E1021 12:00:00.123456 1 x.go:1] y",
		`{"level":"info"}`,
		"ERROR: duplicate key value",
		`10.0.0.1 - - [21/Oct/2026:12:00:00 +0000] "GET / HTTP/1.1" 200 5`,
		"Listening on :8080",
	}
	for _, l := range starts {
		if Continues(l) {
			t.Errorf("Continues(%q) = true", l)
		}
	}
}

func TestClean(t *testing.T) {
	if got := Clean("\x1b[31mred\x1b[0m text\r\n"); got != "red text" {
		t.Errorf("ansi: %q", got)
	}
	if got := Clean("a\x00b\tc\nd\x7f"); got != "ab\tc\nd" {
		t.Errorf("control: %q", got)
	}
	if got := Clean("bad \xff utf8"); got != "bad � utf8" {
		t.Errorf("utf8: %q", got)
	}
	long := Clean(strings.Repeat("é", MaxMessage))
	if len(long) > MaxMessage || !strings.HasSuffix(long, truncated) {
		t.Errorf("truncate: len %d", len(long))
	}
}

func TestParseCRI(t *testing.T) {
	c, ok := ParseCRI("2026-10-21T12:00:00.123456789Z stderr P part one ")
	if !ok || c.Stream != "stderr" || !c.Partial || c.Message != "part one " || c.Time.Nanosecond() != 123456789 {
		t.Errorf("partial: %+v %v", c, ok)
	}
	c, ok = ParseCRI("2026-10-21T12:00:00+00:00 stdout F")
	if !ok || c.Partial || c.Message != "" {
		t.Errorf("empty: %+v %v", c, ok)
	}
	if _, ok := ParseCRI("just a plain line"); ok {
		t.Error("plain line parsed as CRI")
	}
}

func TestMillis(t *testing.T) {
	for in, want := range map[int64]int64{
		1_792_000_000:             1_792_000_000_000,
		1_792_000_000_123:         1_792_000_000_123,
		1_792_000_000_123_456:     1_792_000_000_123,
		1_792_000_000_123_456_789: 1_792_000_000_123,
		0:                         0,
	} {
		if got := Millis(in); got != want {
			t.Errorf("Millis(%d) = %d, want %d", in, got, want)
		}
	}
}
