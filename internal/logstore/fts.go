package logstore

import (
	"slices"
	"strings"
	"unicode"
)

type ftsParts struct {
	match   string // lines must match this
	exclude string // and must not match this
}

// ftsQuery turns what someone typed into FTS5 syntax. Every term must
// match, case-insensitively:
//
//	timeout               a word starting with "timeout"
//	"connection refused"  the exact phrase
//	-healthz              leave out lines with a word starting with "healthz"
//
// Punctuation splits a term into words that must appear in order, so
// SQLSTATE[23000] finds that code, and so do request IDs and paths.
func ftsQuery(text string) ftsParts { return ftsFromTerms(splitTerms(text)) }

func ftsFromTerms(terms []term) ftsParts {
	var pos, neg []string
	for _, t := range terms {
		if !t.phrase {
			t.text = strings.ReplaceAll(t.text, `"`, "")
		}
		if !strings.ContainsFunc(t.text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue // nothing the index can match
		}
		q := `"` + strings.ReplaceAll(t.text, `"`, `""`) + `"`
		if !t.phrase {
			q += "*"
		}
		if t.negate {
			neg = append(neg, q)
		} else {
			pos = append(pos, q)
		}
	}
	return ftsParts{match: strings.Join(pos, " AND "), exclude: strings.Join(neg, " OR ")}
}

type term struct {
	text           string
	phrase, negate bool
	at, end        int // where the whole term sits in the search, in runes
}

func splitTerms(s string) []term {
	var out []term
	rs := []rune(s)
	for i := 0; i < len(rs) && len(out) < 20; {
		if unicode.IsSpace(rs[i]) {
			i++
			continue
		}
		t := term{at: i}
		if rs[i] == '-' && i+1 < len(rs) && !unicode.IsSpace(rs[i+1]) {
			t.negate = true
			i++
		}
		if rs[i] == '"' {
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				j++
			}
			t.text, t.phrase = string(rs[i+1:j]), true
			i = j + 1
		} else {
			// A quoted part keeps its spaces, as in path:"/my files/*".
			j := i
			for j < len(rs) && !unicode.IsSpace(rs[j]) {
				if rs[j] == '"' {
					if k := slices.Index(rs[j+1:], '"'); k >= 0 {
						j += k + 1
					}
				}
				j++
			}
			t.text = string(rs[i:j])
			i = j
		}
		t.end = min(i, len(rs))
		out = append(out, t)
	}
	return out
}
