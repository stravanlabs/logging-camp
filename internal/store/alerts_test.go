package store

import (
	"errors"
	"testing"
)

func TestSilencesAndIncidents(t *testing.T) {
	s, _ := openTemp(t)
	base := int64(1_700_000_000)

	if _, err := s.AddSilence(Silence{Rule: "High CPU", Created: base, Until: base + 3600}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Silence{{Rule: " ", Created: base, Until: base + 1}, {Rule: "x", Created: base, Until: base}} {
		if _, err := s.AddSilence(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}
	if live, _ := s.Silences(base + 3600); len(live) != 0 {
		t.Errorf("expired silence still listed: %+v", live)
	}

	old, _ := s.OpenIncident(Incident{Key: "a", Rule: "High CPU", Host: "web-1", Fired: base})
	s.CloseIncident(old, base+60, false)
	stuck, _ := s.OpenIncident(Incident{Key: "b", Rule: "Host down", Host: "db-1", Fired: base + 10})
	recent, _ := s.OpenIncident(Incident{Key: "c", Rule: "High CPU", Host: "web-2", Fired: base + 5000, Muted: true})
	s.CloseIncident(recent, base+5100, true)

	// Since base+1000: the recent one, and the one still firing however old.
	list, err := s.Incidents(base+1000, 10)
	if err != nil || len(list) != 2 || list[0].ID != recent || list[1].ID != stuck || !list[0].Muted || string(list[1].Detail) != "{}" {
		t.Errorf("incidents = %+v, %v", list, err)
	}
	if open, _ := s.OpenIncidents(); len(open) != 1 || open[0].Key != "b" {
		t.Errorf("open = %+v", open)
	}

	// Pruning drops old resolved incidents and spent silences, but never
	// one still firing.
	if _, err := s.Prune(base + 4000); err != nil {
		t.Fatal(err)
	}
	if all, _ := s.Incidents(0, 10); len(all) != 2 {
		t.Errorf("after prune = %+v", all)
	}
	if n := countRows(t, s, "silences"); n != 0 {
		t.Errorf("silences left = %d", n)
	}
}

func countRows(t *testing.T, s *Store, table string) (n int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
