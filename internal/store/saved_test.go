package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRewriteSearches(t *testing.T) {
	// A file from before saved searches had a split column.
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE saved_searches (id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, query TEXT NOT NULL DEFAULT '',
		host TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '', levels TEXT NOT NULL DEFAULT '', view TEXT NOT NULL DEFAULT '',
		alert TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL);
		INSERT INTO saved_searches (name, query, created) VALUES ('Orders', 'pattern:a', 1), ('Plain', 'timeout', 1)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.AddPin(Pin{Title: "Orders", Kind: "logs", Params: map[string]string{"q": "pattern:a", "host": "api-1"}})
	s.AddPin(Pin{Title: "CPU", Kind: "metric", Params: map[string]string{"q": "pattern:a"}})

	n, err := s.RewriteSearches(func(q string) (string, bool) {
		return strings.ReplaceAll(q, "pattern:a", "pattern:a,b,c"), strings.Contains(q, "pattern:a")
	}, 500)
	if err != nil || n != 2 {
		t.Fatalf("changed %d, %v", n, err)
	}
	list, _ := s.SavedSearches()
	if list[0].Query != "pattern:a,b,c" || list[0].Split != 500 || list[1].Query != "timeout" || list[1].Split != 0 {
		t.Errorf("searches = %+v", list)
	}
	pins, _ := s.Pins()
	if pins[0].Params["q"] != "pattern:a,b,c" || pins[0].Params["host"] != "api-1" || pins[1].Params["q"] != "pattern:a" {
		t.Errorf("pins = %+v", pins)
	}
	// Saving the search again, once someone has checked it, clears the mark.
	if saved, err := s.SaveSearch(list[0], time.Unix(600, 0)); err != nil || saved.Split != 0 {
		t.Errorf("saved = %+v, %v", saved, err)
	}
	if list, _ = s.SavedSearches(); list[0].Split != 0 {
		t.Errorf("still split: %+v", list[0])
	}
}
