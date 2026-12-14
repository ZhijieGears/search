package plain

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/bench/adapt"
	"github.com/ZhijieGears/search/bench/adapt/store"
	"github.com/ZhijieGears/search/gen"
)

const walk = "SET LOCAL enable_seqscan = off; SET LOCAL enable_sort = off; SET LOCAL enable_hashjoin = off; SET LOCAL enable_mergejoin = off; SET LOCAL enable_bitmapscan = off; " +
	"SET LOCAL ivfflat.probes = 10; SET LOCAL ivfflat.iterative_scan = relaxed_order; SET LOCAL ivfflat.max_probes = 32768"

type input struct {
	settings, sql string
	args          []any
	// many asks whether the filter lets more documents through than are compared one by one; exact is the statement for
	// fewer, with the same arguments (contract/openapi.yaml, searchVectors).
	many, exact string
	manyArgs    []any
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
		in := &input{settings: "SET LOCAL jit = off"}
		limit := r.Limit.Or(10)
		statement := func(order string, read int) string {
			sql := fmt.Sprintf(`SELECT key, distance FROM (SELECT d.key, %s AS distance FROM %s.%s_%d v JOIN gear_search.doc_%d d ON d.id = v.doc WHERE %s ORDER BY %s LIMIT %d) x ORDER BY 2, 1 LIMIT %d`,
				far, schema, table, id, id, where, order, read, limit)
			if m, ok := r.MaxDistance.Get(); ok {
				sql = fmt.Sprintf("SELECT * FROM (%s) y WHERE distance <= %g", sql, m)
			}
			return sql
		}
		in.sql = statement("("+far+") + 0", limit)
		if index {
			b := &adapt.Args{}
			in.many = fmt.Sprintf("SELECT count(*) > 20000 FROM (SELECT FROM gear_search.doc_%d d WHERE d.has_vector AND %s LIMIT 20001) x", id, adapt.Where(b, &r.Filter))
			in.manyArgs, in.exact = b.List, in.sql
			// Twice as many for the loose order of pgvector 1.0.0; half of the 20 lists.
			in.sql = statement(far, 2*limit)
		}
		in.args = a.List
		return in
	}
	run := func(v any) any {
		in, _ := v.(*input)
		out := &gen.VectorHits{Exact: !index}
		ctx := context.Background()
		err := pgx.BeginTxFunc(ctx, store.Open().Owner, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, in.settings); err != nil {
				return err
			}
			sql := in.sql
			if index {
				var many bool
				if err := tx.QueryRow(ctx, in.many, in.manyArgs...).Scan(&many); err != nil {
					return err
				}
				if many {
					if _, err := tx.Exec(ctx, walk); err != nil {
						return err
					}
				} else {
					sql, out.Exact = in.exact, true
				}
			}
			rows, err := tx.Query(ctx, sql, in.args...)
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
