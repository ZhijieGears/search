package ops

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

// Up to this many documents let through, each is compared; beyond, the graph is asked. Comparing 20,000 halfvec of 1024
// dimensions takes 26 ms (bench/results/2026-12-14-vectors/filters.txt).
const exactUpTo = 20_000

const (
	minSearch = 400
	// The most hnsw.ef_search takes (pgvector 1.0.0).
	maxSearch = 1000
)

type vectorHit struct {
	doc      int64
	key      gen.Key
	distance float64
}

func (s *Store) nearest(ctx context.Context, tx pgx.Tx, g *generation, v gen.Vector, f *gen.Filter, limit int, exact bool) ([]vectorHit, bool, error) {
	if err := checkVector("the query", v.Model, v.Values, []*generation{g}); err != nil {
		return nil, false, err
	}
	settings := g.settings.Vector.Value
	if !exact && hasGraph(settings) {
		q := &query{}
		where, err := q.where(f, &g.settings)
		if err != nil {
			return nil, false, err
		}
		var many bool
		err = tx.QueryRow(ctx, fmt.Sprintf("SELECT count(*) > %d FROM (SELECT FROM doc_%d d WHERE d.has_vector AND %s LIMIT %d) x", s.ExactUpTo, g.id, where, s.ExactUpTo+1), q.args...).Scan(&many)
		if err != nil {
			return nil, false, err
		}
		if many {
			hits, err := g.graph(ctx, tx, v, f, limit)
			if err != nil || len(hits) == limit {
				return hits, false, err
			}
		}
	}
	hits, err := g.compare(ctx, tx, v, f, limit)
	return hits, true, err
}

func (g *generation) distances(ctx context.Context, tx pgx.Tx, v gen.Vector, ids []int64) (map[int64]float64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	settings := g.settings.Vector.Value
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT doc, (embedding %s $1::real[]::%s) + 0 FROM vector_%d WHERE doc = ANY($2)", operator(settings.Distance), vectorType(settings), g.id), []float32(v.Values), ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]float64, len(ids))
	var id int64
	var d float64
	_, err = pgx.ForEachRow(rows, []any{&id, &d}, func() error {
		out[id] = d
		return nil
	})
	return out, err
}

func operator(d gen.VectorSettingsDistance) string {
	switch d {
	case gen.VectorSettingsDistanceInnerProduct:
		return "<#>"
	case gen.VectorSettingsDistanceL2:
		return "<->"
	case gen.VectorSettingsDistanceCosine:
	}
	return "<=>"
}

func (g *generation) nearestQuery(v gen.Vector, f *gen.Filter) (q *query, where, distance string, err error) {
	q = &query{}
	if where, err = q.where(f, &g.settings); err != nil {
		return nil, "", "", err
	}
	settings := g.settings.Vector.Value
	return q, where, fmt.Sprintf("v.embedding %s %s::real[]::%s", operator(settings.Distance), q.arg([]float32(v.Values)), vectorType(settings)), nil
}

func collectHits(ctx context.Context, tx pgx.Tx, sql string, args []any) ([]vectorHit, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (h vectorHit, err error) {
		return h, r.Scan(&h.doc, &h.key, &h.distance)
	})
}

// + 0 keeps the planner of PostgreSQL 18.7 from the graph.
func (g *generation) compare(ctx context.Context, tx pgx.Tx, v gen.Vector, f *gen.Filter, limit int) ([]vectorHit, error) {
	q, where, distance, err := g.nearestQuery(v, f)
	if err != nil {
		return nil, err
	}
	return collectHits(ctx, tx, fmt.Sprintf(`SELECT d.id, d.key, (%s) + 0 AS distance FROM vector_%d v JOIN doc_%d d ON d.id = v.doc WHERE %s ORDER BY 3, 2 LIMIT %s`,
		distance, g.id, g.id, where, q.arg(limit)), q.args)
}

// The graph is good at the nearest documents, not at what lies behind a crowd of them: where the filter hides those the
// question is about, going on past them found 6 of the 10 nearest (bench/results/2026-12-14-vectors/filters.txt). So the
// nearest are read whether they pass or not, and how many do tells which case it is. None are returned, rather than fewer
// than the limit, when they have to be compared one by one.
func (g *generation) graph(ctx context.Context, tx pgx.Tx, v gen.Vector, f *gen.Filter, limit int) ([]vectorHit, error) {
	first := min(max(2*limit, minSearch), maxSearch)
	err := set(ctx, tx, plans("off"), [][2]string{{"hnsw.iterative_scan", "off"}, {"hnsw.max_scan_tuples", fmt.Sprint(maxScan)}, {"hnsw.ef_search", fmt.Sprint(first)}})
	if err != nil {
		return nil, err
	}
	q, where, distance, err := g.nearestQuery(v, f)
	if err != nil {
		return nil, err
	}
	seen, hits := 0, []vectorHit{}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT d.id, d.key, %s AS distance, (%s) IS TRUE FROM vector_%d v JOIN doc_%d d ON d.id = v.doc ORDER BY distance LIMIT %s`,
		distance, where, g.id, g.id, q.arg(first)), q.args...)
	if err != nil {
		return nil, err
	}
	var h vectorHit
	var passes bool
	_, err = pgx.ForEachRow(rows, []any{&h.doc, &h.key, &h.distance, &passes}, func() error {
		if seen++; passes {
			hits = append(hits, h)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(hits) < min(3*limit, seen/2) {
		against, err := g.against(ctx, tx, f, len(hits), seen)
		if err != nil || against {
			return nil, errors.Join(err, set(ctx, tx, plans("on")))
		}
		if len(hits) < limit {
			if hits, err = g.walk(ctx, tx, v, f, limit); err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(hits, func(a, b vectorHit) int {
		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.key, b.key))
	})
	return hits[:min(len(hits), limit)], set(ctx, tx, plans("on"))
}

func plans(v string) [][2]string {
	return [][2]string{{"enable_seqscan", v}, {"enable_bitmapscan", v}, {"enable_sort", v}, {"enable_hashjoin", v}, {"enable_mergejoin", v}}
}

// against says whether the filter lets through less than half as many of the nearest documents as of all.
func (g *generation) against(ctx context.Context, tx pgx.Tx, f *gen.Filter, passed, seen int) (against bool, err error) {
	if err = set(ctx, tx, plans("on")); err != nil {
		return false, err
	}
	q := &query{}
	where, err := q.where(f, &g.settings)
	if err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, fmt.Sprintf("SELECT %s * 2 * count(*) < %s * count(*) FILTER (WHERE %s) FROM doc_%d d WHERE d.has_vector",
		q.arg(passed)+"::bigint", q.arg(seen)+"::bigint", where, g.id), q.args...).Scan(&against)
	return against, err
}

// The most documents a walk looks at before the rest is compared one by one.
const maxScan = 200_000

// walk reads the graph in the order of distance, tests the filter on each document and goes on until enough have
// passed (pgvector 1.0.0, iterative index scans). The order is a little loose, so it reads more than asked for. A
// statement has to be planned as that walk, whatever the planner expects of the filter.
func (g *generation) walk(ctx context.Context, tx pgx.Tx, v gen.Vector, f *gen.Filter, limit int) ([]vectorHit, error) {
	if err := set(ctx, tx, plans("off"), [][2]string{{"hnsw.iterative_scan", "relaxed_order"}}); err != nil {
		return nil, err
	}
	q, where, distance, err := g.nearestQuery(v, f)
	if err != nil {
		return nil, err
	}
	return collectHits(ctx, tx, fmt.Sprintf(`SELECT d.id, d.key, %s AS distance FROM vector_%d v JOIN doc_%d d ON d.id = v.doc WHERE %s ORDER BY distance LIMIT %s`,
		distance, g.id, g.id, where, q.arg(min(2*limit, limit+maxSearch))), q.args)
}

func set(ctx context.Context, tx pgx.Tx, settings ...[][2]string) error {
	var names, values []string
	for _, some := range settings {
		for _, x := range some {
			names, values = append(names, x[0]), append(values, x[1])
		}
	}
	_, err := tx.Exec(ctx, "SELECT set_config(n, v, true) FROM unnest($1::text[], $2::text[]) x (n, v)", names, values)
	return err
}

func (s *Store) SearchVectors(ctx context.Context, req *gen.SearchVectorsRequest) (*gen.VectorHits, error) {
	out := &gen.VectorHits{}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		hits, exact, err := s.nearest(ctx, tx, g, req.Vector, &req.Filter, req.Limit.Or(10), req.Exact.Value)
		if err != nil {
			return err
		}
		if far, ok := req.MaxDistance.Get(); ok {
			hits = slices.DeleteFunc(hits, func(h vectorHit) bool { return h.distance > far })
		}
		out.Exact, out.Hits = exact, make([]gen.VectorHit, len(hits))
		ids := make([]int64, len(hits))
		for i, h := range hits {
			out.Hits[i] = gen.VectorHit{Key: h.key, Distance: h.distance}
			ids[i] = h.doc
		}
		docs, err := g.contents(ctx, tx, ids, req.Include, false)
		if err != nil {
			return err
		}
		for i, id := range ids {
			include(docs[id], req.Include, &out.Hits[i].Content)
		}
		return nil
	})
	return out, err
}
