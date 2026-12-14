package ops

import (
	"slices"
	"strings"
)

// The words of a document are one tsvector (migrations/00001_indexes.sql): a lexeme for each term of each text field, its
// first byte the field, and one more for each of these counts that the term reaches, marked by a control character, which
// no term has. So the index alone says how often a word occurs in a document, the larger counts rounded down; beyond 8 the
// score hardly moves with them.
var counts = [...]int{1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 16, 24, 32, 64, 128}

// The limit of a tsvector (PostgreSQL 18, section 12.11).
const maxLexemes = 1<<20 - 1

func lexeme(field int, term string, level int) string {
	const fields, marks = "12345678", "\x01\x02\x03\x04\x05\x06\x07\x08\x0b\x0c\x0e\x0f\x10\x11"
	s := fields[field:field+1] + term
	if level > 0 {
		s += marks[level-1 : level]
	}
	return s
}

func counted(n int) float64 {
	i := len(counts) - 1
	for i >= 0 && counts[i] > n {
		i--
	}
	if i < 0 {
		return 0
	}
	return float64(counts[i])
}

func lexemes(out []string, field int, occurrences map[string]int) []string {
	for term, n := range occurrences {
		for level, count := range counts {
			if n < count {
				break
			}
			out = append(out, lexeme(field, term, level))
		}
	}
	return out
}

// quoted writes a lexeme as tsquery reads it (PostgreSQL 18, section 8.11.2).
func quoted(lexeme string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(lexeme) + "'"
}

type lookups struct {
	w   []int
	q   []string
	add []float64
}

func (l *lookups) ask(w int, q string, add float64) {
	l.w, l.q, l.add = append(l.w, w), append(l.q, q), append(l.add, add)
}

func (l *lookups) count(w int, terms []string, fields []int, weights []float64) {
	for _, f := range fields {
		for _, t := range terms {
			before := 0
			for level, count := range counts {
				l.ask(w, quoted(lexeme(f, t, level)), float64(count-before)*weights[f])
				before = count
			}
		}
	}
}

func (l *lookups) any(w int, terms, prefixes []string, fields []int, weights []float64) {
	for _, f := range fields {
		l.ask(w, oneOf(terms, prefixes, []int{f}), weights[f])
	}
}

func oneOf(terms, prefixes []string, fields []int) string {
	var parts []string
	for _, f := range fields {
		for _, p := range prefixes {
			parts = append(parts, quoted(lexeme(f, p, 0))+":*")
		}
		for _, t := range terms {
			if !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(t, p) }) {
				parts = append(parts, quoted(lexeme(f, t, 0)))
			}
		}
	}
	return strings.Join(parts, " | ")
}
