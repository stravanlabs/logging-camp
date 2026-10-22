package logstore

import (
	"sort"
	"strings"
)

// ValueCount is one value of a field or tag, and how many recent matching
// lines have it.
type ValueCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// valueSample caps how many of the newest matching lines Values reads, so
// suggestions stay quick on busy days.
const valueSample = 20_000

// Values lists the most common values of a field or tag among the newest
// lines matching q, for suggestions in the search box. A short name also
// finds nested fields and aliases, as in search.
func (s *Store) Values(q Query, key string, limit int) ([]ValueCount, error) {
	limit = min(max(limit, 1), 100)
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, err := s.compile(q)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	left := valueSample
	for _, d := range s.daysIn(q.From, q.To) {
		if left <= 0 {
			break
		}
		clause, args, ok := d.where(q, c)
		if !ok {
			continue
		}
		d.mu.RLock()
		keys := d.fieldKeys(key)
		tagged := map[int64]string{} // stream id -> its value for a tag
		for _, st := range d.streams {
			if v, ok := st.Tags[key]; ok {
				tagged[st.ID] = v
			}
		}
		d.mu.RUnlock()
		if len(keys) == 0 && len(tagged) == 0 {
			continue
		}
		var cols []string
		var colArgs []any
		for _, k := range keys {
			cols = append(cols, `json_extract(iif(attrs = '', '{}', attrs), ?)`)
			colArgs = append(colArgs, `$."`+k+`"`)
		}
		v := "NULL"
		if len(cols) == 1 {
			v = cols[0]
		} else if len(cols) > 1 {
			v = "coalesce(" + strings.Join(cols, ", ") + ")"
		}
		all := append(append(colArgs, args...), left)
		rows, err := d.db.Query(`SELECT stream, `+v+` FROM lines WHERE `+clause+` ORDER BY ts DESC LIMIT ?`, all...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var stream int64
			var val any
			if err := rows.Scan(&stream, &val); err != nil {
				rows.Close()
				return nil, err
			}
			left--
			str := ""
			// Fields are stored as strings, so json_extract gives text.
			switch x := val.(type) {
			case nil:
				str = tagged[stream]
			case string:
				str = x
			case []byte:
				str = string(x)
			}
			if str != "" && len(str) <= 100 && !strings.Contains(str, "\n") {
				counts[str]++
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	out := make([]ValueCount, 0, len(counts))
	for v, n := range counts {
		out = append(out, ValueCount{v, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Value < out[j].Value
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
