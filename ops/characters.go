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
// among the documents the pairs found, bring them above that (bench/results/2026-12-14-relevance/analysis.txt). They are
// counted in the texts of the first documents only: looking them up in the index would read a good part of all documents
// for each.
const reranked = 1000

// No score falls here, so these hits stay before those that are not among them (contract/openapi.yaml, searchText).
func (q *textQuery) rerank(ctx context.Context, tx pgx.Tx, hits []textHit, mean float64) error {
	if len(q.parsed.characters) == 0 || len(hits) == 0 {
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
	tf := make([][]float64, len(q.parsed.characters))
	with := make([]float64, len(tf))
	for i := range tf {
		tf[i] = make([]float64, len(hits))
	}
	var id int64
	var terms []string
	_, err = pgx.ForEachRow(rows, []any{&id, &terms}, func() error {
		for i, ways := range q.parsed.characters {
			n := 0.0
			for _, f := range q.fields {
				for _, c := range ways {
					n += counted(beginning(terms[f], c)) * q.weights[f]
				}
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
			hits[k].score += idf * (k1 + 1) * tf[i][k] / (tf[i][k] + k1*(1-b+b*hits[k].len/mean))
		}
	}
	for k := range hits {
		hits[k].score = math.Floor(hits[k].score*1e6+0.5) / 1e6
	}
	slices.SortFunc(hits, byScore)
	return nil
}

func beginning(terms, character string) int { return strings.Count(terms, " "+character) }
