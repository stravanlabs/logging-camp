package logstore

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/stravan-labs/logging-camp/internal/logparse"
)

// The search box understands fields as well as words:
//
//	status:500              a field or tag equals a value (any case)
//	status:500,502          any of these values
//	path:/api/*             a glob; * matches anything
//	status:>=500            >, >=, < and <= compare numbers
//	duration_ms:100..500    a range, ends included
//	user_id:*               the field is present
//	-path:/health*          leave these lines out
//	host:web-* source:*nginx* level:error,warn
//	pattern:1a2b3c4d        lines like this one (see Patterns)
//
// key:value only counts as a field when some line has that field or tag,
// so a search for localhost:8080 still finds the text. A short name also
// finds nested fields (click_id finds body.click_id), and status, method
// and path look at the names other apps use for them (status_code,
// http.method, uri and so on).

var fieldTerm = regexp.MustCompile(`^([A-Za-z_@][\w.@/-]*):(.+)$`)

type fieldOp int

const (
	opEq fieldOp = iota
	opGlob
	opExists
	opGt
	opGte
	opLt
	opLte
	opRange
)

type fieldFilter struct {
	key    string
	op     fieldOp
	values []string // opEq and opGlob: any may match
	lo, hi float64  // number comparisons
	negate bool
}

// compiled is a Query ready to run: stream conditions, full-text parts,
// level numbers and field filters.
type compiled struct {
	sf     streamFilter
	fts    ftsParts
	levels []int // nil means any
	fields []fieldFilter

	patterns, notPatterns []uint32
}

// compile reads the search text. Callers hold s.mu, since telling fields
// from text looks at which fields the stored days have.
func (s *Store) compile(q Query) (compiled, error) {
	if len(q.Host) > maxGlob || len(q.Source) > maxGlob {
		return compiled{}, fmt.Errorf("%w: host and source can be up to %d characters", ErrInvalid, maxGlob)
	}
	c := compiled{sf: q.streams()}
	var levels []string
	var notLevels []string
	var text []term
	for _, t := range splitTerms(q.Text) {
		m := fieldTerm.FindStringSubmatch(t.text)
		if t.phrase || m == nil || strings.HasPrefix(m[2], "//") {
			text = append(text, t)
			continue
		}
		key, val := m[1], unquote(m[2])
		for _, v := range splitValues(m[2]) {
			if len(v) > maxGlob {
				return c, fmt.Errorf("%w: %s: values can be up to %d characters", ErrInvalid, key, maxGlob)
			}
		}
		switch {
		case key == "host" || key == "source":
			g := globAny(splitValues(m[2]))
			if key == "host" {
				c.sf.hosts = append(c.sf.hosts, matcher{g, t.negate})
			} else {
				c.sf.sources = append(c.sf.sources, matcher{g, t.negate})
			}
		case key == "level":
			for _, v := range splitValues(m[2]) {
				lv := logparse.NormalizeLevel(v)
				if v == "other" || v == "none" {
					lv = "other"
				}
				if lv == "" {
					return c, fmt.Errorf("%w: level:%s: use error, warn, info, debug or other", ErrInvalid, v)
				}
				if t.negate {
					notLevels = append(notLevels, lv)
				} else {
					levels = append(levels, lv)
				}
			}
		case key == "pattern":
			for _, v := range splitValues(m[2]) {
				id, err := ParsePattern(v)
				if err != nil {
					return c, err
				}
				if t.negate {
					c.notPatterns = append(c.notPatterns, id)
				} else {
					c.patterns = append(c.patterns, id)
				}
			}
		case s.knownKey(key):
			f, err := parseField(key, m[2], val)
			if err != nil {
				return c, err
			}
			f.negate = t.negate
			c.fields = append(c.fields, f)
		default:
			// Not a field anything has: search for the text instead.
			t.text, t.phrase = key+":"+val, true
			text = append(text, t)
		}
	}
	c.fts = ftsFromTerms(text)
	c.levels = levelNums(q.Levels, levels, notLevels)
	return c, nil
}

func parseField(key, raw, val string) (fieldFilter, error) {
	f := fieldFilter{key: key}
	num := func(s string) (float64, error) {
		n, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
		if err != nil {
			return 0, fmt.Errorf("%w: %s:%s needs a number", ErrInvalid, key, raw)
		}
		return n, nil
	}
	var err error
	switch {
	case raw == "*":
		f.op = opExists
	case strings.HasPrefix(raw, ">="):
		f.op = opGte
		f.lo, err = num(raw[2:])
	case strings.HasPrefix(raw, "<="):
		f.op = opLte
		f.lo, err = num(raw[2:])
	case strings.HasPrefix(raw, ">"):
		f.op = opGt
		f.lo, err = num(raw[1:])
	case strings.HasPrefix(raw, "<"):
		f.op = opLt
		f.lo, err = num(raw[1:])
	case strings.Contains(raw, "..") && !strings.HasPrefix(raw, `"`):
		a, b, _ := strings.Cut(raw, "..")
		f.op = opRange
		if f.lo, err = num(a); err == nil {
			f.hi, err = num(b)
		}
	default:
		f.op = opEq
		f.values = splitValues(raw)
		if raw != val {
			f.values = []string{val} // quoted: one value, commas and all
		}
		for _, v := range f.values {
			if strings.Contains(v, "*") {
				f.op = opGlob
			}
		}
	}
	return f, err
}

// splitValues splits a,b,c, leaving a quoted value whole.
func splitValues(raw string) []string {
	if strings.HasPrefix(raw, `"`) {
		return []string{unquote(raw)}
	}
	var out []string
	for _, v := range strings.Split(raw, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func unquote(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return strings.Trim(s, `"`)
}

// levelNums intersects the level buttons with level: terms. nil means any
// level; an empty slice means none can match.
func levelNums(buttons, want, notWant []string) []int {
	allowed := func(lv string) bool {
		return (len(buttons) == 0 || slices.Contains(buttons, lv)) &&
			(len(want) == 0 || slices.Contains(want, lv)) && !slices.Contains(notWant, lv)
	}
	if len(buttons) == 0 && len(want) == 0 && len(notWant) == 0 {
		return nil
	}
	nums := []int{}
	for i, lv := range Levels {
		if allowed(lv) {
			nums = append(nums, i)
		}
	}
	return nums
}

// knownKey reports whether any stored line has this field (or a field it
// is an alias for) or any stream has this tag.
func (s *Store) knownKey(key string) bool {
	for _, d := range s.days {
		d.mu.RLock()
		ok := d.hasField(key)
		d.mu.RUnlock()
		if ok {
			return true
		}
	}
	return false
}

// hasField is knownKey for one day. Callers hold d.mu.
func (d *day) hasField(key string) bool {
	if len(d.fieldKeys(key)) > 0 {
		return true
	}
	for _, st := range d.streams {
		if _, ok := st.Tags[key]; ok {
			return true
		}
	}
	return false
}

// fieldKeys lists the stored field names a search for key looks at: the
// key and its aliases, and nested fields ending in them, so click_id also
// finds body.click_id. Callers hold d.mu.
func (d *day) fieldKeys(key string) []string {
	var keys []string
	for _, a := range logparse.AliasesOf(key) {
		if d.fields[a] > 0 {
			keys = append(keys, a)
		}
	}
	for name := range d.fields {
		for _, a := range logparse.AliasesOf(key) {
			if strings.HasSuffix(name, "."+a) && !slices.Contains(keys, name) {
				keys = append(keys, name)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// fieldSQL is the condition for one field filter in one day. It matches a
// stream tag or a line attribute. ok is false when nothing in the day can
// match, so the day can be skipped.
func (d *day) fieldSQL(f fieldFilter) (cond string, args []any, prefilter string, ok bool) {
	d.mu.RLock()
	keys := d.fieldKeys(f.key)
	var ids []string
	for _, st := range d.streams {
		if v, has := st.Tags[f.key]; has && f.matchValue(v) {
			ids = append(ids, strconv.FormatInt(st.ID, 10))
		}
	}
	d.mu.RUnlock()

	var parts []string
	if len(ids) > 0 {
		parts = append(parts, "stream IN ("+strings.Join(ids, ",")+")")
	}
	for _, k := range keys {
		// col adds the attribute's JSON path for one use of it, so the
		// arguments stay in the order the placeholders appear.
		col := func() string {
			args = append(args, `$."`+k+`"`)
			return `json_extract(iif(attrs = '', '{}', attrs), ?)`
		}
		switch f.op {
		case opExists:
			parts = append(parts, col()+" IS NOT NULL")
		case opEq:
			ph := strings.TrimSuffix(strings.Repeat("?,", len(f.values)), ",")
			parts = append(parts, "lower("+col()+") IN ("+ph+")")
			for _, v := range f.values {
				args = append(args, strings.ToLower(v))
			}
		case opGlob:
			var ors []string
			for _, v := range f.values {
				ors = append(ors, col()+` LIKE ? ESCAPE '\'`)
				args = append(args, likePattern(v))
			}
			parts = append(parts, "("+strings.Join(ors, " OR ")+")")
		default:
			cmp := map[fieldOp]string{opGt: "> ?", opGte: ">= ?", opLt: "< ?", opLte: "<= ?", opRange: "BETWEEN ? AND ?"}[f.op]
			parts = append(parts, "("+col()+" GLOB '[-+.0-9]*' AND CAST("+col()+" AS REAL) "+cmp+")")
			args = append(args, f.lo)
			if f.op == opRange {
				args = append(args, f.hi)
			}
		}
	}
	if len(parts) == 0 {
		if f.negate {
			return "", nil, "", true // nothing to leave out
		}
		return "", nil, "", false
	}
	cond = "coalesce((" + strings.Join(parts, " OR ") + "), 0)"
	if f.negate {
		return "NOT " + cond, args, "", true
	}
	// Only lines whose own fields can match: the full-text index narrows
	// them down before the exact check.
	if len(ids) == 0 {
		prefilter = f.ftsPrefilter(keys)
	}
	return cond, args, prefilter, true
}

// matchValue checks a tag value against the filter in Go.
func (f fieldFilter) matchValue(v string) bool {
	switch f.op {
	case opExists:
		return true
	case opEq:
		return slices.ContainsFunc(f.values, func(w string) bool { return strings.EqualFold(v, w) })
	case opGlob:
		return slices.ContainsFunc(f.values, func(w string) bool { return glob(strings.ToLower(w)).MatchString(strings.ToLower(v)) })
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return false
	}
	switch f.op {
	case opGt:
		return n > f.lo
	case opGte:
		return n >= f.lo
	case opLt:
		return n < f.lo
	case opLte:
		return n <= f.lo
	}
	return n >= f.lo && n <= f.hi
}

// ftsPrefilter is an index query that every matching line also matches:
// the field name's words followed by the value's, in the attrs column.
func (f fieldFilter) ftsPrefilter(keys []string) string {
	var alts []string
	for _, k := range keys {
		words := ftsWords(k)
		prefix := false
		switch f.op {
		case opEq, opGlob:
			if len(f.values) != 1 || strings.ContainsAny(f.values[0], "<>&") {
				break // escaped in the stored JSON, so the words differ
			}
			v := f.values[0]
			if f.op == opGlob {
				v, _, _ = strings.Cut(v, "*")
				prefix = true
			}
			words = append(words, ftsWords(v)...)
		}
		if len(words) == 0 {
			return ""
		}
		p := `"` + strings.Join(words, " ") + `"`
		if prefix {
			p += "*"
		}
		alts = append(alts, p)
	}
	if len(alts) == 0 {
		return ""
	}
	return "attrs : (" + strings.Join(alts, " OR ") + ")"
}

// ftsWords splits text the way the full-text index does.
func ftsWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// likePattern turns a glob into a LIKE pattern.
func likePattern(g string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`, `*`, `%`)
	return r.Replace(g)
}
