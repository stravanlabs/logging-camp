package server

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/logstore"
	"github.com/stravan-labs/logging-camp/internal/model"
	"github.com/stravan-labs/logging-camp/internal/store"
)

func TestMovePatterns(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	dir := t.TempDir()
	logs, err := logstore.Open(dir, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var lines []model.LogLine
	for i, status := range []int{200, 200, 500} {
		lines = append(lines, model.LogLine{Ts: now.Add(-time.Duration(i) * time.Second).UnixMilli(),
			Message: fmt.Sprintf(`{"message":"request completed","method":"GET","path":"/orders/%d","status":%d}`, i, status)})
	}
	if _, err := logs.Ingest(model.LogPayload{Host: "api-1", Lines: lines}, now); err != nil {
		t.Fatal(err)
	}
	logs.Close()
	// The version before grouped every request line as one pattern.
	files, _ := filepath.Glob(filepath.Join(dir, "*.db"))
	db, err := sql.Open("sqlite", "file:"+files[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE lines SET pattern = 43981`); err != nil { // 0000abcd
		t.Fatal(err)
	}
	db.Close()
	if logs, err = logstore.Open(dir, 7*24*time.Hour); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { logs.Close() })
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	srv := New(Config{APIKeys: []string{"secret"}, UI: UIConfig{Auth: "off"}}, st, logs, nil, nil, "test", quiet)
	srv.now = func() time.Time { return now }

	for _, ss := range []store.SavedSearch{
		{Name: "Order errors", Query: "pattern:0000abcd level:error", Alert: &store.SearchAlert{Op: ">", Threshold: 0, Window: "5m"}},
		{Name: "Gone", Query: "pattern:00000099"},
		{Name: "Plain", Query: "status:>=500"},
	} {
		if _, err := st.SaveSearch(ss, now); err != nil {
			t.Fatal(err)
		}
	}
	st.AddPin(store.Pin{Title: "Orders", Kind: "logs", Params: map[string]string{"q": "-pattern:0000abcd", "host": "api-1"}})
	st.AddPin(store.Pin{Title: "CPU", Kind: "metric", Params: map[string]string{"metric": "cpu.usage_pct"}})

	if err := srv.movePatterns(); err != nil {
		t.Fatal(err)
	}
	ok := logstore.PatternName(logparse.PatternID(`request completed "GET /orders/<num>" 2xx`))
	failed := logstore.PatternName(logparse.PatternID(`request completed "GET /orders/<num>" 5xx`))
	searches, _ := st.SavedSearches()
	if q := searches[1].Query; q != "pattern:0000abcd,"+ok+","+failed+" level:error" || searches[1].Split != now.Unix() {
		t.Errorf("saved search = %+v", searches[1])
	}
	if searches[0].Query != "pattern:00000099" || searches[2].Query != "status:>=500" || searches[0].Split != 0 {
		t.Errorf("others changed: %+v", searches)
	}
	pins, _ := st.Pins()
	if q := pins[0].Params["q"]; q != "-pattern:0000abcd,"+ok+","+failed || pins[0].Params["host"] != "api-1" {
		t.Errorf("pin = %v", pins[0].Params)
	}
	if v, _ := st.Meta(patternVersionKey); v != fmt.Sprint(logparse.PatternVersion) {
		t.Errorf("version = %q", v)
	}
	// Once per version: a search saved since is left alone.
	searches[0].Query = "pattern:0000abcd"
	st.SaveSearch(searches[0], now)
	srv.movePatterns()
	if again, _ := st.SavedSearches(); again[0].Query != "pattern:0000abcd" {
		t.Errorf("moved twice: %q", again[0].Query)
	}

	// A saved search says when its patterns have gone quiet for a day.
	h := srv.Handler()
	auth := map[string]string{"Authorization": "Bearer secret"}
	quietOf := func(path string) map[string]string {
		t.Helper()
		var res struct{ Searches []json.RawMessage }
		json.Unmarshal(do(t, h, "GET", path, nil, auth).Body.Bytes(), &res)
		out := map[string]string{}
		for _, raw := range res.Searches {
			var row struct {
				Name  string
				Quiet json.RawMessage
			}
			json.Unmarshal(raw, &row)
			out[row.Name] = string(row.Quiet)
		}
		return out
	}
	if got := quietOf("/api/v1/searches"); got["Order errors"] != "" || got["Gone"] != "{}" || got["Plain"] != "" {
		t.Errorf("quiet now = %q", got)
	}
	srv.now = func() time.Time { return now.Add(25 * time.Hour) }
	if got := quietOf("/api/v1/alerts"); len(got) != 1 || got["Order errors"] != fmt.Sprintf(`{"last":%d}`, now.UnixMilli()) {
		t.Errorf("quiet a day later = %q", got)
	}

	var seen struct{ Patterns []logstore.PatternSeen }
	rec := do(t, h, "GET", "/api/v1/logs/patterns/"+failed+",00000099,"+failed, nil, auth)
	json.Unmarshal(rec.Body.Bytes(), &seen)
	if len(seen.Patterns) != 1 || seen.Patterns[0].ID != failed || !strings.HasSuffix(seen.Patterns[0].Template, "5xx") {
		t.Errorf("seen = %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, h, "GET", "/api/v1/logs/patterns/nope", nil, auth); rec.Code != 400 {
		t.Errorf("bad id = %d", rec.Code)
	}
}
