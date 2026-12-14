package ops

import (
	"slices"
	"strings"
)

// The words of a document are one tsvector: a lexeme for each term of each text field, its first byte the field, and
// one more for each of these counts that the term reaches, marked by a control character, which no term has. So the
// index alone says how often a word occurs in a document, the larger counts rounded down; beyond 8 the score hardly
// moves with them.
var counts = [...]int32{1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 16, 24, 32, 64, 128}

// The limit of a tsvector (PostgreSQL 18, section 12.11).
const maxLexemes = 1<<20 - 1

func lexeme(field int, term string, level int) string {
	s := string(rune('1'+field)) + term
	if level > 0 {
		s += string(rune(level))
	}
	return s
}

// counted rounds a count down to one of counts.
func counted(n int) float64 {
	i := len(counts) - 1
	for i >= 0 && int(counts[i]) > n {
		i--
	}
	if i < 0 {
		return 0
	}
	return float64(counts[i])
}

func lexemes(out []string, field int, occurrences map[string]int32) []string {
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

// lookups are the questions a search puts to the index of words: for a document that has the query q, the word w
// counts add more.
type lookups struct {
	w   []int32
	q   []string
	add []float64
}

func (l *lookups) ask(w int, q string, add float64) {
	l.w, l.q, l.add = append(l.w, int32(w)), append(l.q, q), append(l.add, add)
}

// count asks how often the terms occur in the fields.
func (l *lookups) count(w int, terms []string, fields []int, weights []float64) {
	for _, f := range fields {
		for _, t := range terms {
			before := int32(0)
			for level, count := range counts {
				l.ask(w, quoted(lexeme(f, t, level)), float64(count-before)*weights[f])
				before = count
			}
		}
	}
}

// any asks whether one of the terms, or a term that begins with one of the prefixes, occurs in a field.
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
