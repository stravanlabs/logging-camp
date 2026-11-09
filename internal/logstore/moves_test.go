package logstore

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stravan-labs/logging-camp/internal/logparse"
	"github.com/stravan-labs/logging-camp/internal/model"
)

func TestPatternMoves(t *testing.T) {
	s := open(t, t.TempDir())
	var lines []model.LogLine
	for i := range 6 {
		status := 200
		if i >= 4 {
			status = 500
		}
		lines = append(lines, model.LogLine{Ts: ms(noon.Add(-time.Duration(i) * time.Minute)),
			Message: fmt.Sprintf(`{"message":"request completed","method":"GET","path":"/api/v1/offers/%d","status":%d}`, i, status)})
	}
	lines = append(lines, model.LogLine{Ts: ms(noon), Message: "worker 3 started"})
	if _, err := s.Ingest(model.LogPayload{Host: "api-1", Lines: lines}, noon); err != nil {
		t.Fatal(err)
	}
	// An older version grouped every request line as one pattern. Today
	// they split by status.
	const old = 0xabcd
	for _, d := range s.days {
		if _, err := d.db.Exec(`UPDATE lines SET pattern = ? WHERE message = 'request completed'`, old); err != nil {
			t.Fatal(err)
		}
	}
	ok := logparse.PatternID(`request completed "GET /api/v1/offers/<num>" 2xx`)
	failed := logparse.PatternID(`request completed "GET /api/v1/offers/<num>" 5xx`)

	moves, err := s.PatternMoves([]uint32{old, 0x99}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 1 || !slices.Equal(moves[old], []uint32{ok, failed}) {
		t.Fatalf("moves = %x", moves)
	}
	if newest, _ := s.PatternMoves([]uint32{old}, 1); !slices.Equal(newest[old], []uint32{ok}) {
		t.Errorf("newest line only = %x", newest)
	}

	// The search keeps its old ID, for the older lines, and gains the new
	// ones. A quoted phrase is text, not a term.
	o, a, b := PatternName(old), PatternName(ok), PatternName(failed)
	q := fmt.Sprintf(`café pattern:%s -pattern:0000ffff,%s "pattern:%s" level:error`, o, o, o)
	want := fmt.Sprintf(`café pattern:%s,%s,%s -pattern:0000ffff,%s,%s,%s "pattern:%s" level:error`, o, a, b, o, a, b, o)
	if got, split := MovePatterns(q, moves); got != want || !split {
		t.Errorf("moved (split %v)\n got %s\nwant %s", split, got, want)
	}
	if got, split := MovePatterns(q, map[uint32][]uint32{old: {old}}); got != q || split {
		t.Errorf("nothing moved, but got %s (split %v)", got, split)
	}
	// A pattern whose text changed, but which didn't split.
	if got, split := MovePatterns("pattern:"+o, map[uint32][]uint32{old: {ok}}); got != "pattern:"+o+","+a || split {
		t.Errorf("renamed = %s (split %v)", got, split)
	}
	if keep, drop := PatternTerms(want); !slices.Equal(keep, []uint32{old, ok, failed}) || !slices.Equal(drop, []uint32{0xffff, old, ok, failed}) {
		t.Errorf("terms = %x, %x", keep, drop)
	}

	seen, err := s.PatternsSeen([]uint32{failed, 0x99})
	if err != nil || len(seen) != 1 || seen[failed].Template != `request completed "GET /api/v1/offers/<num>" 5xx` ||
		seen[failed].Last != ms(noon.Add(-4*time.Minute)) || seen[failed].ID != b {
		t.Errorf("seen = %+v, %v", seen, err)
	}
}
