package logparse

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 22, 3, 0, 0, 0, time.UTC)

func TestLineTime(t *testing.T) {
	utc := func(s string) time.Time { tt, _ := time.Parse(time.RFC3339Nano, s); return tt.UTC() }
	cases := []struct {
		line  string
		want  time.Time
		zoned bool
	}{
		{"2026-10-22T02:59:50.123Z DEBUG warp", utc("2026-10-22T02:59:50.123Z"), true},
		{"2026-10-22T02:59:50-05:00 boot", utc("2026-10-22T07:59:50Z"), true},
		{"2026-10-22 02:59:50,123 INFO django", utc("2026-10-22T02:59:50.123Z"), false},
		{"2026-10-22 02:59:50.123 UTC [81] LOG:  checkpoint", utc("2026-10-22T02:59:50.123Z"), true},
		{"[2026-10-22 02:59:50] production.INFO: hi", utc("2026-10-22T02:59:50Z"), false},
		{"2026/10/22 02:59:50 [error] 12#12: upstream timed out", utc("2026-10-22T02:59:50Z"), false},
		{`10.0.1.5 - - [22/Oct/2026:02:59:50 +0200] "GET / HTTP/1.1" 200 5`, utc("2026-10-22T00:59:50Z"), true},
		{"Oct 22 02:59:50 web-1 sshd[81]: Accepted key", utc("2026-10-22T02:59:50Z"), false},
		{"Dec 31 23:59:59 web-1 cron: late", utc("2025-12-31T23:59:59Z"), false}, // last year's
		{"[Wed Oct 22 02:59:50.500000 2026] [php:error] boom", utc("2026-10-22T02:59:50.5Z"), false},
		{"E1022 02:59:50.000001 1 reflector.go:1] failed", utc("2026-10-22T02:59:50.000001Z"), false},
	}
	for _, c := range cases {
		st, ok := LineTime(c.line, now)
		if !ok || !st.Time.Equal(c.want) || st.Zoned != c.zoned {
			t.Errorf("LineTime(%q) = %v zoned=%v ok=%v, want %v zoned=%v", c.line, st.Time, st.Zoned, ok, c.want, c.zoned)
		}
	}
	for _, line := range []string{"no time here", "12:00 meeting", "version 2026.10.22"} {
		if _, ok := LineTime(line, now); ok {
			t.Errorf("LineTime(%q) found a time", line)
		}
	}
	chicago, _ := time.LoadLocation("America/Chicago")
	st, _ := LineTime("2026-10-21 21:59:50 local", now)
	if got := st.In(chicago); !got.Equal(utc("2026-10-22T02:59:50Z")) {
		t.Errorf("In(Chicago) = %v", got)
	}
}

func TestTimeValue(t *testing.T) {
	for in, want := range map[string]int64{
		"2026-10-22T02:59:50.5Z": 1792637990500,
		"1792637990.5":           1792637990500, // zap: float seconds
		"1792637990500":          1792637990500, // pino: milliseconds
		"1792637990500000000":    1792637990500, // nanoseconds
	} {
		st, ok := TimeValue(in)
		if !ok || st.Time.UnixMilli() != want || !st.Zoned {
			t.Errorf("TimeValue(%q) = %v ok=%v", in, st.Time.UnixMilli(), ok)
		}
	}
	for _, in := range []string{"0.042", "42", "2026-10-22", "soon"} {
		if _, ok := TimeValue(in); ok {
			t.Errorf("TimeValue(%q) accepted", in)
		}
	}
}

func TestAnalyzeJSON(t *testing.T) {
	e := Analyze(`{"time":"2026-10-22T02:59:50.000Z","level":"info","msg":"request completed","method":"POST","path":"/api/v1/clicks","status":201,"duration_ms":42,"body":{"offer_id":12,"tags":["a","b"]},"note":null}`, now)
	if e.Message != "request completed" || e.Level != Info || !e.Time.Zoned || e.Time.Time.Second() != 50 {
		t.Errorf("entry = %+v", e)
	}
	want := map[string]string{"method": "POST", "path": "/api/v1/clicks", "status": "201", "duration_ms": "42", "body.offer_id": "12", "body.tags": `["a","b"]`}
	if len(e.Attrs) != len(want) {
		t.Errorf("attrs = %v", e.Attrs)
	}
	for k, v := range want {
		if e.Attrs[k] != v {
			t.Errorf("attrs[%s] = %q, want %q", k, e.Attrs[k], v)
		}
	}

	// A 500 is an error even when logged as info; a 422 with no level is a warning.
	if e := Analyze(`{"level":"info","msg":"done","status":500}`, now); e.Level != Error {
		t.Errorf("500 level = %q", e.Level)
	}
	if e := Analyze(`{"message":"validation failed","statusCode":422}`, now); e.Level != Warn || e.Message != "validation failed" {
		t.Errorf("422 = %+v", e)
	}
	// pino numbers, and no message at all.
	if e := Analyze(`{"level":50,"time":1792637990500,"req":{"method":"GET"}}`, now); e.Level != Error || e.Message != "" || e.Attrs["req.method"] != "GET" || e.Time.Time.UnixMilli() != 1792637990500 {
		t.Errorf("pino = %+v", e)
	}
	// A stack trace moves into the message.
	if e := Analyze(`{"level":"error","msg":"boom","err":{"type":"Error","stack":"Error: boom\n    at main (app.js:1:1)"}}`, now); e.Message != "boom\nError: boom\n    at main (app.js:1:1)" || e.Attrs["err.type"] != "Error" {
		t.Errorf("stack = %+v", e)
	}
	// Docker's json-file wrapper around an app's JSON line.
	if e := Analyze(`{"log":"{\"level\":\"warn\",\"msg\":\"slow\"}\n","stream":"stderr","time":"2026-10-22T02:59:50Z"}`, now); e.Message != "slow" || e.Level != Warn || e.Attrs["stream"] != "stderr" || e.Time.IsZero() {
		t.Errorf("docker = %+v", e)
	}
	// Pretty-printed JSON is still JSON.
	if e := Analyze("{\n  \"event\": \"conversion.created\",\n  \"data\": {\"amount\": 12.5}\n}", now); e.Message != "conversion.created" || e.Attrs["data.amount"] != "12.5" {
		t.Errorf("pretty = %+v", e)
	}
	// An object keyed by IDs stays one field instead of one per ID; one
	// keyed by names is a record, flattened as usual.
	e = Analyze(`{"msg":"search","body":{"networks":{"120":{"sub_id":"a"},"124":{"sub_id":"b"}},"lists":{"01kew44ysvrhfsea9t1d4t39cs":1},"p95":{"v1":2}}}`, now)
	if e.Attrs["body.networks"] != `{"120":{"sub_id":"a"},"124":{"sub_id":"b"}}` || e.Attrs["body.lists"] != `{"01kew44ysvrhfsea9t1d4t39cs":1}` || e.Attrs["body.p95.v1"] != "2" || len(e.Attrs) != 3 {
		t.Errorf("ID-keyed = %v", e.Attrs)
	}
	// Not JSON after all: left alone.
	if e := Analyze(`{not json}`, now); e.Message != "{not json}" || e.Attrs != nil {
		t.Errorf("bad json = %+v", e)
	}
}

func TestAnalyzeLogfmt(t *testing.T) {
	e := Analyze(`time=2026-10-22T02:59:50Z level=warn msg="slow query" duration=1.2s table=clicks`, now)
	if e.Message != "slow query" || e.Level != Warn || !e.Time.Zoned || e.Attrs["duration"] != "1.2s" || e.Attrs["table"] != "clicks" || len(e.Attrs) != 2 {
		t.Errorf("logfmt = %+v", e)
	}
	// Prose with an = in it isn't logfmt.
	if e := Analyze(`Retrying with backoff=2s after error`, now); e.Attrs != nil || e.Message != "Retrying with backoff=2s after error" {
		t.Errorf("prose = %+v", e)
	}
}

func TestAnalyzeMonolog(t *testing.T) {
	e := Analyze(`[2026-10-22 02:59:50] production.INFO: API request {"method":"POST","uri":"/api/v1/conversions","payload":{"click_id":"c-123456","amount":49.99},"status":202} []`, now)
	if e.Message != "[2026-10-22 02:59:50] production.INFO: API request" || e.Level != Info || e.Time.Zoned || e.Time.Time.Hour() != 2 {
		t.Errorf("monolog = %+v", e)
	}
	if e.Attrs["payload.click_id"] != "c-123456" || e.Attrs["status"] != "202" || e.Attrs["uri"] != "/api/v1/conversions" {
		t.Errorf("monolog attrs = %v", e.Attrs)
	}
	// Laravel writes exception traces into the context with real newlines.
	trace := "[2026-10-22 02:59:50] production.ERROR: Disk full {\"userId\":7,\"exception\":\"[object] (QueryException(code: 53100): Disk full at Connection.php:825)\n[stacktrace]\n#0 Connection.php(779): runQueryCallback()\n#1 {main}\n\"} "
	e = Analyze(trace, now)
	if e.Level != Error || e.Attrs["userId"] != "7" || !strings.HasPrefix(e.Message, "[2026-10-22 02:59:50] production.ERROR: Disk full\n[object] (QueryException") || !strings.HasSuffix(e.Message, "#1 {main}") {
		t.Errorf("laravel trace = %q %v", e.Message, e.Attrs)
	}
	// A brace in the message itself isn't the context.
	e = Analyze(`[2026-10-22 02:59:50] local.DEBUG: Processed {job} in 5ms {"queue":"default"}`, now)
	if e.Message != "[2026-10-22 02:59:50] local.DEBUG: Processed {job} in 5ms" || e.Attrs["queue"] != "default" || e.Level != Debug {
		t.Errorf("brace in message = %+v", e)
	}
}

func TestAnalyzeTrailingJSON(t *testing.T) {
	e := Analyze(`Webhook received: {"event":"order.paid","order":{"id":"A-1042"}}`, now)
	if e.Message != "Webhook received:" || e.Attrs["event"] != "order.paid" || e.Attrs["order.id"] != "A-1042" {
		t.Errorf("one line = %+v", e)
	}
	e = Analyze("Webhook payload received:\n{\n  \"event\": \"conversion.created\"\n}", now)
	if e.Message != "Webhook payload received:" || e.Attrs["event"] != "conversion.created" {
		t.Errorf("block = %+v", e)
	}
	if e := Analyze("PHP Fatal error: boom\n#0 {main}", now); e.Attrs != nil || e.Level != Error {
		t.Errorf("stack trace = %+v", e)
	}
	if !ContinuesAfter("Webhook payload received:", "{") || ContinuesAfter("done", "{") {
		t.Error("ContinuesAfter misjudged a JSON block")
	}
}

func TestAnalyzeAccessLog(t *testing.T) {
	line := `10.0.1.5 - bob [22/Oct/2026:02:59:50 +0000] "POST /checkout?step=2 HTTP/1.1" 502 157 "https://shop.test/cart" "Mozilla/5.0 (iPhone)" 0.312`
	e := Analyze(line, now)
	want := map[string]string{"ip": "10.0.1.5", "user": "bob", "method": "POST", "path": "/checkout", "query": "step=2", "status": "502",
		"bytes": "157", "referer": "https://shop.test/cart", "user_agent": "Mozilla/5.0 (iPhone)", "request_time": "0.312"}
	for k, v := range want {
		if e.Attrs[k] != v {
			t.Errorf("attrs[%s] = %q, want %q", k, e.Attrs[k], v)
		}
	}
	if e.Message != line || e.Level != Error || !e.Time.Zoned {
		t.Errorf("access = %+v", e)
	}
	if e := Analyze(`10.0.1.5 - - [22/Oct/2026:02:59:50 +0000] "GET /health HTTP/1.1" 200 2 "-" "kube-probe/1.31" rt=0.001 uct="0.000"`, now); e.Attrs["rt"] != "0.001" || e.Attrs["uct"] != "0.000" || e.Attrs["referer"] != "" || e.Level != Info {
		t.Errorf("timings = %+v", e)
	}
}

func TestCapAttrs(t *testing.T) {
	attrs := map[string]string{"long": strings.Repeat("x", 5000)}
	for i := range 150 {
		attrs["deep.nested.field"+string(rune('a'+i%26))+strings.Repeat("z", i/26)] = "v"
	}
	got := CapAttrs(attrs)
	if len(got) != MaxAttrs+1 || got[DroppedAttrs] != "51" {
		t.Errorf("kept %d, dropped %q", len(got), got[DroppedAttrs])
	}
	if v := got["long"]; len(v) > MaxAttrValue || !strings.HasSuffix(v, "…") {
		t.Errorf("long value kept %d bytes", len(v))
	}
}

func TestRedact(t *testing.T) {
	r := NewRedactor([]string{"email"})
	cases := map[string]string{
		`login password=hunter2 user=pat`:                                   `login password=[redacted] user=pat`,
		`GET /reset?token=abc123&next=/home`:                                `GET /reset?token=[redacted]&next=/home`,
		`{"user":"pat","password":"hunter 2","api_key":"k-1"}`:              `{"user":"pat","password":"[redacted]","api_key":"[redacted]"}`,
		`Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.payload12`:              `Authorization: [redacted]`,
		`calling api with Bearer abcdefghijkl0123`:                          `calling api with Bearer [redacted]`,
		`connect postgres://app:s3cret@db:5432/shop`:                        `connect postgres://app:[redacted]@db:5432/shop`,
		`jwt eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.SflKxwRJSMeKKF2QT4fw`: `jwt [redacted]`,
		`charged card 4242 4242 4242 4242 ok`:                               `charged card [redacted card] ok`,
		`signup email=pat@example.com`:                                      `signup email=[redacted]`,
		`key AKIAIOSFODNN7EXAMPLE leaked`:                                   `key [redacted] leaked`,
		// Gaps found in the security review.
		`connecting to redis://:S3cretPass@cache:6379/0`:                                                   `connecting to redis://:[redacted]@cache:6379/0`,
		`db url postgres://app:p@ssw0rd@db:5432/x`:                                                         `db url postgres://app:[redacted]@db:5432/x`,
		`login failed for bob, password: hunter2`:                                                          `login failed for bob, password: [redacted]`,
		`aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`:                                 `aws_secret_access_key = [redacted]`,
		`params {'password': 'hunter2', 'user': 'bob'}`:                                                    `params {'password': '[redacted]', 'user': 'bob'}`,
		`--password hunter2`:                                                                               `--password [redacted]`,
		`keytool -storepass changeit -alias web`:                                                           `keytool -storepass [redacted] -alias web`,
		`mysql -uroot -phunter2`:                                                                           `mysql -uroot -p[redacted]`,
		`pwd=hunter2`:                                                                                      `pwd=[redacted]`,
		`pushing with ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789`:                                            `pushing with [redacted]`,
		`slack token xoxb-123456789012-1234567890123-AbCdEfGhIjKlMnOpQrStUvWx`:                             `slack token [redacted]`,
		`stripe sk_live_51HabcdEFGhijklMNOPqrstUVwxyz0123456789`:                                           `stripe [redacted]`,
		`GET https://maps.googleapis.com/maps/api/geocode/json?key=AIzaSyA1234567890abcdefghijklmnopqrstu`: `GET https://maps.googleapis.com/maps/api/geocode/json?key=[redacted]`,
		`posting to https://hooks.slack.com/services/T00000000/B00000000/XXXXXXXXXXXXXXXXXXXXXXXX`:         `posting to https://hooks.slack.com/services/[redacted]`,
		`GET /s3/obj?X-Amz-Credential=AKIA&X-Amz-Signature=abcdef0123456789abcdef`:                         `GET /s3/obj?X-Amz-Credential=AKIA&X-Amz-Signature=[redacted]`,
		`session token: 9f8e7d6c5b4a39281706aa`:                                                            `session token: [redacted]`,
		`signup email: pat@example.com`:                                                                    `signup email: [redacted]`,
		// Left alone: not secrets.
		`order 1792637168418 placed`:        `order 1792637168418 placed`,
		`token_count=512 password_hash=abc`: `token_count=512 password_hash=abc`,
		`Invalid token: expired`:            `Invalid token: expired`,
		`basic authentication failed`:       `basic authentication failed`,
		`clone ssh://git@github.com:22/x`:   `clone ssh://git@github.com:22/x`,
		`GET http://h:8080/?next=a@b`:       `GET http://h:8080/?next=a@b`,
		`mysql -h db -P3306 shop`:           `mysql -h db -P3306 shop`,
		`app --password-file /run/db`:       `app --password-file /run/db`,
		`password_hash: abc`:                `password_hash: abc`,
		`design=modern config=prod`:         `design=modern config=prod`,
	}
	for in, want := range cases {
		if got := r.Text(in); got != want {
			t.Errorf("Text(%q)\n got %q\nwant %q", in, got, want)
		}
		// The agent masks, then the server masks again: no change.
		if twice := r.Text(r.Text(in)); twice != want {
			t.Errorf("Text twice (%q) = %q", in, twice)
		}
	}
	if got := r.Text(`"GET /health?token=8f2a9c01 HTTP/1.1"`); r.Text(got) != `"GET /health?token=[redacted] HTTP/1.1"` {
		t.Errorf("query in an access line = %q", r.Text(got))
	}
	attrs := map[string]string{"pwd": "hunter2", "headers.authorization": "Bearer x", "user.password": "p", "password_reset.sent_at": "today", "token_count": "5", "csrf_token": "abc", "note": "token=xyz"}
	r.Apply("", attrs)
	for k, want := range map[string]string{"pwd": Redacted, "headers.authorization": Redacted, "user.password": Redacted, "password_reset.sent_at": "today", "token_count": "5", "csrf_token": Redacted, "note": "token=" + Redacted} {
		if attrs[k] != want {
			t.Errorf("attrs[%s] = %q, want %q", k, attrs[k], want)
		}
	}
	var off *Redactor
	if off.Text("password=x") != "password=x" {
		t.Error("nil redactor masked something")
	}
}
