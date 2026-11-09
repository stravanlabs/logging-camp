package logstore

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

func TestFieldSearch(t *testing.T) {
	s := open(t, t.TempDir())
	s.Redactor = logparse.NewRedactor(nil)
	at := func(sec int) int64 { return ms(noon.Add(time.Duration(sec-100) * time.Second)) }
	lines := []model.LogLine{
		{Ts: at(1), Message: `{"msg":"clicked","method":"POST","path":"/api/v1/clicks","status":201,"duration_ms":42}`},
		{Ts: at(2), Message: `{"level":"info","msg":"converted","method":"POST","path":"/api/v1/conversions","status":500,"duration_ms":1830}`},
		{Ts: at(3), Message: `{"message":"invalid offer","statusCode":422,"uri":"/api/v1/offers/77"}`},
		{Ts: at(4), Message: "upstream localhost:8080 refused connection"},
		{Ts: at(5), Message: `10.0.1.5 - - [21/Oct/2026:11:58:25 +0000] "GET /checkout HTTP/1.1" 502 157 "-" "curl/8"`},
		{Ts: at(6), Message: `{"msg":"signup","email":"pat@example.com","password":"hunter2"}`},
		{Ts: at(7), Message: `{"msg":"tag <b>&</b>","note":"a<b","body":{"click_id":"c-42"}}`},
	}
	if _, err := s.Ingest(model.LogPayload{Host: "api-1", Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "prod"}, Lines: []model.LogLine{{Ts: at(8), Message: "deploy done"}}}, noon); err != nil {
		t.Fatal(err)
	}
	base := Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1}
	search := func(text string) string {
		t.Helper()
		q := base
		q.Text = text
		got, err := s.Search(q)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		var out []string
		for _, l := range got {
			out = append(out, strings.Fields(l.Message + " -")[0])
		}
		slices.Reverse(out)
		return strings.Join(out, ",")
	}
	cases := map[string]string{
		"status:500":                   "converted",
		"status:>=500":                 "converted,10.0.1.5",
		"status:500,502":               "converted,10.0.1.5",
		"status:4*":                    "invalid", // statusCode, via the alias
		"-status:200..299":             "converted,invalid,upstream,10.0.1.5,signup,tag,deploy",
		"path:/api/v1/*":               "clicked,converted,invalid", // uri counts as a path
		"path:/API/V1/CLICKS":          "clicked",
		"method:post -path:*conv*":     "clicked",
		"duration_ms:100..2000":        "converted",
		"duration_ms:<100":             "clicked",
		"duration_ms:*":                "clicked,converted",
		"localhost:8080":               "upstream", // not a field anything has, so text
		"env:prod":                     "deploy",   // a tag
		"env:prod deploy":              "deploy",
		"-env:prod level:other":        "upstream,signup,tag",
		"level:error":                  "converted,10.0.1.5",
		"host:web-* OR":                "",
		"host:api-1 -level:info,other": "converted,invalid,10.0.1.5",
		"note:a<b":                     "tag",
		`note:"a<b"`:                   "tag",
		"converted status:500":         "converted",
		"click_id:c-42":                "tag", // finds body.click_id
		"body.click_id:*":              "tag",
		"clicked status:500":           "",
	}
	for text, want := range cases {
		if got := search(text); got != want {
			t.Errorf("search %q = %q, want %q", text, got, want)
		}
	}

	q := base
	q.Text = "status:>abc"
	if _, err := s.Search(q); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad number: err = %v", err)
	}
	q.Text = "level:loud"
	if _, err := s.Search(q); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad level: err = %v", err)
	}
	q.Text = "status:>=500"
	hist, err := s.Histogram(q, 60_000)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, b := range hist {
		for _, c := range b.Counts {
			total += c
		}
	}
	if total != 2 {
		t.Errorf("histogram counted %d lines", total)
	}

	// Parsed and masked on the way in.
	q.Text = "signup"
	got, _ := s.Search(q)
	if len(got) != 1 || got[0].Attrs["password"] != "[redacted]" || got[0].Attrs["email"] != "pat@example.com" {
		t.Errorf("signup = %+v", got)
	}
	q.Text = "converted"
	got, _ = s.Search(q)
	if len(got) != 1 || got[0].Level != "error" || got[0].Message != "converted" {
		t.Errorf("converted = %+v", got)
	}

	// Field names survive a restart.
	dir := s.dir
	s.Close()
	s2 := open(t, dir)
	if !s2.knownKey("duration_ms") || s2.knownKey("nope") {
		t.Error("fields not reloaded")
	}
}

func TestValues(t *testing.T) {
	s := open(t, t.TempDir())
	at := func(sec int) int64 { return ms(noon.Add(time.Duration(sec-100) * time.Second)) }
	var lines []model.LogLine
	for i, st := range []int{200, 200, 200, 404, 500, 200} {
		lines = append(lines, model.LogLine{Ts: at(i), Message: fmt.Sprintf(`{"msg":"done","status":%d,"body":{"click_id":"c-%d"}}`, st, i%2)})
	}
	if _, err := s.Ingest(model.LogPayload{Host: "api-1", Tags: map[string]string{"env": "prod"}, Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ingest(model.LogPayload{Host: "web-1", Tags: map[string]string{"env": "dev"}, Lines: []model.LogLine{{Ts: at(9), Message: "hi"}}}, noon); err != nil {
		t.Fatal(err)
	}
	q := Query{From: ms(noon.Add(-time.Hour)), To: ms(noon) + 1}
	vals := func(q Query, key string) string {
		t.Helper()
		got, err := s.Values(q, key, 10)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, v := range got {
			out = append(out, fmt.Sprintf("%s=%d", v.Value, v.Count))
		}
		return strings.Join(out, " ")
	}
	if got := vals(q, "status"); got != "200=4 404=1 500=1" {
		t.Errorf("status values = %s", got)
	}
	if got := vals(q, "click_id"); got != "c-0=3 c-1=3" {
		t.Errorf("click_id (nested) values = %s", got)
	}
	if got := vals(q, "env"); got != "prod=6 dev=1" {
		t.Errorf("env (tag) values = %s", got)
	}
	q.Text = "-status:200"
	if got := vals(q, "status"); got != "404=1 500=1" {
		t.Errorf("values within a search = %s", got)
	}
	if got := vals(q, "nope"); got != "" {
		t.Errorf("unknown key = %q", got)
	}
}
