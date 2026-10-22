package logparse

import "testing"

func TestPattern(t *testing.T) {
	cases := []struct{ in, want string }{
		{"user 42 logged in from 10.0.0.7", "user <num> logged in from <ip>"},
		{"user 7 logged in from 10.0.0.9:51234", "user <num> logged in from <ip>"},
		{"request completed", "request completed"},
		{"[2026-10-22 03:32:41] production.INFO: API request", "[<time>] production.INFO: API request"},
		{`10.0.1.146 - - [22/Oct/2026:03:32:42 +0000] "POST /api/v1/clicks?token=abc HTTP/1.1" 201 8740 "-" "sdk/2.4" 0.033`,
			`<ip> "POST /api/v1/clicks" 2xx`},
		{`10.0.1.9 - - [22/Oct/2026:03:32:42 +0000] "GET /api/v1/offers/77 HTTP/1.1" 404 12 "-" "sdk/2.4"`,
			`<ip> "GET /api/v1/offers/<num>" 4xx`},
		{"Order c-309006 failed for bob@example.com after 1500ms", "Order <id> failed for <email> after <num>ms"},
		{"job 550e8400-e29b-41d4-a716-446655440000 took 5.3s.", "job <id> took <num>s."},
		{"cache miss key=user:42 ttl=30", "cache miss key=<*> ttl=<*>"},
		{`User "bob" not found`, `User "<*>" not found`},
		{"GET /search?q=shoes&page=2 done", "GET /search?<*> done"},
		{"PHP Fatal error: Uncaught Exception in /var/www/app.php:123\n#0 {main}", "PHP Fatal error: Uncaught Exception in /var/www/app.php:<num>"},
		{"Oct 22 03:32:41 web-1 sshd[1234]: Accepted key", "<time> web-1 sshd[<num>]: Accepted key"},
		{"listening on ipv4 port 8080 with utf8 and v2", "listening on ipv4 port <num> with utf8 and v2"},
		{"deadline exceeded after 2026-10-22T03:32:41.123Z", "deadline exceeded after <time>"},
		{`payload {"id": 42, "name": "x"}`, `payload {"id": <*>, "name": <*>}`},
		{"", ""},
	}
	for _, c := range cases {
		if got := Pattern(c.in); got != c.want {
			t.Errorf("Pattern(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	if PatternID("a") == PatternID("b") || PatternID("a") != PatternID("a") || PatternID("") == 0 {
		t.Error("PatternID should be stable and distinct")
	}
}
