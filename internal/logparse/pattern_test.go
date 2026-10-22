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
		if got := Pattern(c.in, nil); got != c.want {
			t.Errorf("Pattern(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
	if PatternID("a") == PatternID("b") || PatternID("a") != PatternID("a") || PatternID("") == 0 {
		t.Error("PatternID should be stable and distinct")
	}
}

func TestPatternRequest(t *testing.T) {
	cases := []struct {
		msg   string
		attrs map[string]string
		want  string
	}{
		{"request completed", map[string]string{"method": "GET", "path": "/api/v1/offers/77", "status": "200", "duration_ms": "89"},
			`request completed "GET /api/v1/offers/<num>" 2xx`},
		{"request completed", map[string]string{"method": "get", "path": "/api/v1/offers/78?page=2", "status": "503"},
			`request completed "GET /api/v1/offers/<num>" 5xx`},
		// Laravel's context, and OpenTelemetry's names, with the route
		// preferred over the path.
		{"[2026-10-22 15:00:49] production.INFO: API request", map[string]string{"method": "POST", "uri": "/api/v1/clicks", "status": "201"},
			`[<time>] production.INFO: API request "POST /api/v1/clicks" 2xx`},
		{"handled", map[string]string{"http.request.method": "GET", "http.route": "/offers/{id}", "url.path": "/offers/9", "http.response.status_code": "404"},
			`handled "GET /offers/{id}" 4xx`},
		{"fetched", map[string]string{"method": "GET", "url": "https://partner.example.com/feed/42.xml?key=x"},
			`fetched "GET /feed/<id>"`},
		// Laravel: a path with no leading slash, a route name that isn't a
		// path, and fields under context.
		{"API request", map[string]string{"request_method": "POST", "route_name": "orders.items.store", "request_path": "api/orders/9b2f6c1e-4d3a-4e8b-a1f0-5c7d2e9a8b31/items", "status_code": "422"},
			`API request "POST /api/orders/<id>/items" 4xx`},
		{"API request", map[string]string{"context.method": "GET", "route": "users.index", "context.path": "api/users", "context.status": "200"},
			`API request "GET /api/users" 2xx`},
		// A message that names its request already gets the status alone.
		{"GET /api/v1/offers/7 200 in 9ms", map[string]string{"method": "GET", "path": "/api/v1/offers/7", "status": "200"},
			`GET /api/v1/offers/<num> <num> in <num>ms 2xx`},
		{"upstream failed", map[string]string{"status": "502"}, "upstream failed 5xx"},
		// Not requests: no HTTP method or status.
		{"config loaded", map[string]string{"path": "/etc/app/config.yaml"}, "config loaded"},
		{"job done", map[string]string{"status": "done", "method": "sync", "path": "/tmp/x"}, "job done"},
		{"odd", map[string]string{"status": "999"}, "odd"},
		{"saved", map[string]string{"method": "PUT", "path": "notes.txt"}, `saved`},
	}
	for _, c := range cases {
		if got := Pattern(c.msg, c.attrs); got != c.want {
			t.Errorf("Pattern(%q, %v)\n got %q\nwant %q", c.msg, c.attrs, got, c.want)
		}
	}
}
