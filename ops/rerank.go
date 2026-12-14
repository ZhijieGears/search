package ops

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Pairs of characters alone rank like the words of a dictionary; the single characters, weighed by how rare they are
// among the documents the pairs found, bring them above that (bench/results/2026-12-14-relevance/analysis.txt). They and
// the common words are counted in the texts of the first documents only: looking them up in the index would read a good
// part of all documents for each.
const reranked = 1000

// extra is what adds to the scores without finding a document: a term, or the beginning of terms. once says that it counts
// once in a field (searchText of contract/openapi.yaml).
type extra struct {
	terms, beginnings []string
	once              bool
}

func (q *textQuery) extra() []extra {
	var out []extra
	for _, c := range q.parsed.characters {
		out = append(out, extra{beginnings: c})
	}
	for _, w := range q.parsed.words {
		if w.common {
			terms, prefixes := w.counted()
			out = append(out, extra{terms, prefixes, len(prefixes)+len(w.instead) > 0})
		}
	}
	return out
}

func (e *extra) in(terms string) float64 {
	n := 0.0
	for _, t := range e.terms {
		n += counted(occurrences(terms, t))
	}
	for _, b := range e.beginnings {
		n += counted(strings.Count(terms, " "+b))
	}
	if e.once {
		return min(n, 1)
	}
	return n
}

// occurrences counts a term between spaces, where one space may end an occurrence and begin the next (the terms of
// migrations/00001_indexes.sql).
func occurrences(terms, term string) int {
	n := 0
	for {
		i := strings.Index(terms, " "+term+" ")
		if i < 0 {
			return n
		}
		n++
		terms = terms[i+1+len(term):]
	}
}

// No score falls here, so these hits stay before those that are not among them (contract/openapi.yaml, searchText).
func (q *textQuery) rerank(ctx context.Context, tx pgx.Tx, hits []textHit, extra []extra) error {
	if len(extra) == 0 || len(hits) == 0 {
		return nil
	}
	ids := make([]int64, len(hits))
	at := make(map[int64]int, len(hits))
	for i, h := range hits {
		ids[i], at[h.doc] = h.doc, i
	}
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT doc, terms FROM body_%d WHERE doc = ANY($1)", q.g.id), ids)
	if err != nil {
		return err
	}
	tf := make([][]float64, len(extra))
	with := make([]float64, len(extra))
	for i := range tf {
		tf[i] = make([]float64, len(hits))
	}
	var id int64
	var terms []string
	_, err = pgx.ForEachRow(rows, []any{&id, &terms}, func() error {
		for i := range extra {
			n := 0.0
			for _, f := range q.fields {
				n += extra[i].in(terms[f]) * q.weights[f]
			}
			if tf[i][at[id]] = n; n > 0 {
				with[i]++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for i := range tf {
		idf := math.Log(1 + (float64(len(hits))-with[i]+0.5)/(with[i]+0.5))
		for k := range hits {
			hits[k].score += idf * (k1 + 1) * tf[i][k] / (tf[i][k] + k1*(1-b+b*hits[k].len/q.mean))
		}
	}
	for k := range hits {
		hits[k].score = math.Floor(hits[k].score*1e6+0.5) / 1e6
	}
	slices.SortFunc(hits, byScore)
	return nil
}
