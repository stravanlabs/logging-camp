package store

import (
	"errors"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/model"
)

func TestEvents(t *testing.T) {
	s, path := openTemp(t)
	base := int64(1_700_000_000)

	// Sent events: one for every chart, one for a host.
	if _, err := s.AddEvent(Event{Ts: base, Kind: "deploy", Title: "  api v42  "}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEvent(Event{Ts: base + 10, Kind: "note", Title: "disk swapped", Host: "db-1", Tags: map[string]string{"by": "ops"}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Event{{Ts: base, Kind: "deploy"}, {Ts: base, Kind: "note", Title: "x", Host: "bad host"}} {
		if _, err := s.AddEvent(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}

	// A host that boots again is noticed from its uptime.
	meta := func(up int64) *model.HostMeta { return &model.HostMeta{UptimeSeconds: up} }
	at := func(off int64) time.Time { return time.Unix(base+off, 0) }
	s.Ingest(model.Payload{Host: "web-1", Meta: meta(5000)}, at(0))
	s.Ingest(model.Payload{Host: "web-1", Meta: meta(5060)}, at(60)) // still up
	s.Ingest(model.Payload{Host: "web-1", Meta: meta(30)}, at(400))  // rebooted at +370
	s.Ingest(model.Payload{Host: "web-1"}, at(460))                  // no meta: says nothing
	s.Ingest(model.Payload{Host: "web-1", Meta: meta(150)}, at(520)) // same boot

	// An app's first version is only recorded; a new one is a deploy.
	for _, v := range []struct {
		version string
		want    bool
	}{{"1.0", false}, {"1.0", false}, {"1.1", true}} {
		if got, err := s.NoteVersion("checkout", "prod", v.version, base+600); err != nil || got != v.want {
			t.Errorf("NoteVersion(%s) = %v, %v", v.version, got, err)
		}
	}
	if got, _ := s.NoteVersion("checkout", "staging", "1.1", base+600); got {
		t.Error("another env's first version counted as a deploy")
	}

	all, err := s.Events(base-1, base+1000, "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"api v42", "disk swapped", "web-1 restarted", "checkout 1.1 deployed (was 1.0)"}
	if len(all) != len(want) {
		t.Fatalf("events = %+v", all)
	}
	for i, e := range all {
		if e.Title != want[i] {
			t.Errorf("event %d = %q, want %q", i, e.Title, want[i])
		}
	}
	if r := all[2]; r.Ts != base+370 || r.Kind != "restart" || r.Host != "web-1" || !r.Auto {
		t.Errorf("restart = %+v", r)
	}
	if d := all[3]; d.Service != "checkout" || d.Tags["env"] != "prod" || !d.Auto {
		t.Errorf("deploy = %+v", d)
	}

	// One host's charts get its own events and the ones for everyone.
	mine, _ := s.Events(base-1, base+1000, "db-1")
	if len(mine) != 2 || mine[0].Title != "api v42" || mine[1].Tags["by"] != "ops" {
		t.Errorf("db-1 events = %+v", mine)
	}

	// Versions survive a restart, so the same version isn't a new deploy.
	s.Close()
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, _ := s2.NoteVersion("checkout", "prod", "1.1", base+700); got {
		t.Error("reopened store forgot the version")
	}
	if err := s2.DeleteEvent(all[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := s2.DeleteEvent(all[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete = %v", err)
	}
	if _, err := s2.Prune(base + 500); err != nil {
		t.Fatal(err)
	}
	if left, _ := s2.Events(0, base+1000, ""); len(left) != 1 || left[0].Service != "checkout" {
		t.Errorf("after delete and prune = %+v", left)
	}
}
