// Package plain asks a table of vectors for the nearest ones in one statement, with or without an index.
package plain

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/bench/adapt"
	"github.com/ZhijieGears/search/bench/adapt/store"
	"github.com/ZhijieGears/search/gen"
)

type input struct {
	settings, sql string
	args          []any
}

func Candidate(schema, table, script string, index bool) (func(c map[string]any) any, func(in any) any) {
	prepare := func(c map[string]any) any {
		r := &gen.SearchVectorsRequest{}
		adapt.Request(c, r)
		ctx := context.Background()
		s := store.Open()
		id, err := s.Tables(ctx, string(r.Index), schema, script)
		if err != nil {
			panic(err)
		}
		var distance, kind string
		err = s.Owner.QueryRow(ctx, `SELECT g.settings->'vector'->>'distance', format_type(a.atttypid, a.atttypmod) FROM gear_search.generation g, pg_attribute a
			WHERE g.id = $1 AND a.attrelid = format('gear_search.vector_%s', $1::bigint)::regclass AND a.attname = 'embedding'`, id).Scan(&distance, &kind)
		if err != nil {
			panic(err)
		}
		a := &adapt.Args{}
		far := fmt.Sprintf("v.embedding %s %s::real[]::%s", map[string]string{"cosine": "<=>", "l2": "<->", "inner_product": "<#>"}[distance], a.Add([]float32(r.Vector.Values)), kind)
		where := adapt.Where(a, &r.Filter)
		in := &input{}
		limit, order := r.Limit.Or(10), far
		if index {
			// Twice as many for the loose order, as the Gear asks its graph. Of the 20 lists it has to read 16: with the default, 4, it passed 39 of the 45 cases, with 10 42.
			in.settings = "SET LOCAL enable_seqscan = off; SET LOCAL enable_sort = off; SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off; SET LOCAL enable_bitmapscan = off; SET LOCAL ivfflat.probes = 16; SET LOCAL ivfflat.iterative_scan = relaxed_order; SET LOCAL ivfflat.max_probes = 32768"
			limit *= 2
		} else {
			in.settings = "SET LOCAL jit = off"
			order = "(" + far + ") + 0"
		}
		in.sql = fmt.Sprintf(`SELECT key, distance FROM (SELECT d.key, %s AS distance FROM %s.%s_%d v JOIN gear_search.doc_%d d ON d.id = v.doc WHERE %s ORDER BY %s LIMIT %d) x ORDER BY 2, 1 LIMIT %d`,
			far, schema, table, id, id, where, order, limit, r.Limit.Or(10))
		if m, ok := r.MaxDistance.Get(); ok {
			in.sql = fmt.Sprintf("SELECT * FROM (%s) y WHERE distance <= %s", in.sql, a.Add(m))
		}
		in.args = a.List
		return in
	}
	run := func(v any) any {
		in := v.(*input)
		out := &gen.VectorHits{Exact: !index}
		ctx := context.Background()
		err := pgx.BeginTxFunc(ctx, store.Open().Owner, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, in.settings); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, in.sql, in.args...)
			if err != nil {
				return err
			}
			out.Hits, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (h gen.VectorHit, err error) { return h, r.Scan(&h.Key, &h.Distance) })
			return err
		})
		if err != nil {
			return err
		}
		return out
	}
	return prepare, run
}
