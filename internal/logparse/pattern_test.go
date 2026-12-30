package logparse

import (
	"fmt"
	"hash/fnv"
	"testing"
)

type patternCase struct {
	msg   string
	attrs map[string]string
	want  string
}

var plainCases = []patternCase{
	{"user 42 logged in from 10.0.0.7", nil, "user <num> logged in from <ip>"},
	{"user 7 logged in from 10.0.0.9:51234", nil, "user <num> logged in from <ip>"},
	{"request completed", nil, "request completed"},
	{"[2026-10-22 03:32:41] production.INFO: API request", nil, "[<time>] production.INFO: API request"},
	{`10.0.1.146 - - [22/Oct/2026:03:32:42 +0000] "POST /api/v1/clicks?token=abc HTTP/1.1" 201 8740 "-" "sdk/2.4" 0.033`, nil,
		`<ip> "POST /api/v1/clicks" 2xx`},
	{`10.0.1.9 - - [22/Oct/2026:03:32:42 +0000] "GET /api/v1/offers/77 HTTP/1.1" 404 12 "-" "sdk/2.4"`, nil,
		`<ip> "GET /api/v1/offers/<num>" 4xx`},
	{"Order c-309006 failed for bob@example.com after 1500ms", nil, "Order <id> failed for <email> after <num>ms"},
	{"job 550e8400-e29b-41d4-a716-446655440000 took 5.3s.", nil, "job <id> took <num>s."},
	{"cache miss key=user:42 ttl=30", nil, "cache miss key=<*> ttl=<*>"},
	{`User "bob" not found`, nil, `User "<*>" not found`},
	{"GET /search?q=shoes&page=2 done", nil, "GET /search?<*> done"},
	{"PHP Fatal error: Uncaught Exception in /var/www/app.php:123\n#0 {main}", nil, "PHP Fatal error: Uncaught Exception in /var/www/app.php:<num>"},
	{"Oct 22 03:32:41 web-1 sshd[1234]: Accepted key", nil, "<time> web-1 sshd[<num>]: Accepted key"},
	{"listening on ipv4 port 8080 with utf8 and v2", nil, "listening on ipv4 port <num> with utf8 and v2"},
	{"deadline exceeded after 2026-10-22T03:32:41.123Z", nil, "deadline exceeded after <time>"},
	{`payload {"id": 42, "name": "x"}`, nil, `payload {"id": <*>, "name": <*>}`},
	{"", nil, ""},
}

var requestCases = []patternCase{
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

func TestPattern(t *testing.T) {
	for _, c := range plainCases {
		if got := Pattern(c.msg, nil); got != c.want {
			t.Errorf("Pattern(%q)\n got %q\nwant %q", c.msg, got, c.want)
		}
	}
	if PatternID("a") == PatternID("b") || PatternID("a") != PatternID("a") || PatternID("") == 0 {
		t.Error("PatternID should be stable and distinct")
	}
}

func TestPatternRequest(t *testing.T) {
	for _, c := range requestCases {
		if got := Pattern(c.msg, c.attrs); got != c.want {
			t.Errorf("Pattern(%q, %v)\n got %q\nwant %q", c.msg, c.attrs, got, c.want)
		}
	}
}

// patternSum fingerprints what Pattern makes of every line above. Saved
// searches and pins hold pattern IDs, which are hashes of patterns, so a
// change to the rules can leave them matching no new lines.
const patternSum = "250bcdc45b3e9d5c"

func TestPatternSum(t *testing.T) {
	h := fnv.New64a()
	for _, c := range append(plainCases[:len(plainCases):len(plainCases)], requestCases...) {
		fmt.Fprintln(h, Pattern(c.msg, c.attrs))
	}
	if sum := fmt.Sprintf("%016x", h.Sum64()); sum != patternSum {
		t.Errorf("What Pattern makes of the test lines changed. If lines already stored would now group "+
			"differently, raise PatternVersion, so the server moves saved searches and pins to the new "+
			"patterns when it starts. Then set patternSum to %q.", sum)
	}
}
