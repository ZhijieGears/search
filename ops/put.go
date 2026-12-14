package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ZhijieGears/search/gen"
)

// errChanged says that the generations changed between reading their settings and locking the index.
var errChanged = errors.New("the generations changed")

// prepared runs a write whose rows are analysed before its transaction, so that no lock is held meanwhile.
func (s *Store) prepared(ctx context.Context, index gen.Name, prepare func(gs []*generation) error, f func(tx pgx.Tx, gs []*generation) error) error {
	for {
		var gs []*generation
		err := again(ctx, func() error {
			return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) (err error) {
				gs, err = generations(ctx, tx, index)
				return err
			})
		})
		if err != nil {
			return err
		}
		if err := prepare(gs); err != nil {
			return err
		}
		err = s.write(ctx, index, lockShared, func(tx pgx.Tx, now []*generation) error {
			if !slices.EqualFunc(gs, now, func(a, b *generation) bool { return a.id == b.id && a.state == b.state }) {
				return errChanged
			}
			return f(tx, now)
		})
		if !errors.Is(err, errChanged) {
			return err
		}
	}
}

func (s *Store) PutDocuments(ctx context.Context, req *gen.PutDocumentsRequest) (*gen.PutResult, error) {
	var rows [][]*row
	var out *gen.PutResult
	err := s.prepared(ctx, req.Index, func(gs []*generation) error {
		if err := checkDocuments(req.Documents, gs); err != nil {
			return err
		}
		rows = make([][]*row, len(gs))
		for i, g := range gs {
			var err error
			if rows[i], err = g.rows(ctx, s.lexical, req.Documents); err != nil {
				return err
			}
		}
		return nil
	}, func(tx pgx.Tx, gs []*generation) error {
		for i, g := range gs {
			r, err := g.put(ctx, tx, rows[i])
			if err != nil {
				return err
			}
			if i == 0 {
				out = r
			}
		}
		return nil
	})
	return out, err
}

type stored struct {
	id     int64
	digest []byte
}

// put brings the rows, sorted by key, into the tables of the generation.
func (g *generation) put(ctx context.Context, tx pgx.Tx, rows []*row) (*gen.PutResult, error) {
	old, err := g.locked(ctx, tx, rows)
	if err != nil {
		return nil, err
	}
	ids := make(map[string]int64, len(rows))
	for left := rows; ; {
		missing := make([]*row, 0, len(left))
		for _, r := range left {
			if _, ok := old[r.key]; !ok {
				missing = append(missing, r)
			}
		}
		made, err := g.insert(ctx, tx, missing)
		if err != nil {
			return nil, err
		}
		for k, id := range made {
			ids[k] = id
		}
		if len(made) == len(missing) {
			break
		}
		// Another writer made some of them in the meantime and has committed.
		left = slices.DeleteFunc(missing, func(r *row) bool { _, ok := made[r.key]; return ok })
		more, err := g.locked(ctx, tx, left)
		if err != nil {
			return nil, err
		}
		for k, v := range more {
			old[k] = v
		}
	}
	var changed, fresh []*row
	for _, r := range rows {
		if o, ok := old[r.key]; !ok {
			fresh = append(fresh, r)
		} else if ids[r.key] = o.id; string(o.digest) != string(r.digest) {
			changed = append(changed, r)
		}
	}
	if err := g.replace(ctx, tx, changed, ids); err != nil {
		return nil, err
	}
	if err := g.fill(ctx, tx, slices.Concat(fresh, changed), ids); err != nil {
		return nil, err
	}
	vectors := map[int64][]float32{}
	for _, r := range rows {
		if r.vector != nil {
			vectors[ids[r.key]] = r.vector
		}
	}
	moved, err := g.setVectors(ctx, tx, vectors)
	if err != nil {
		return nil, err
	}
	out := &gen.PutResult{Created: len(fresh), Replaced: len(changed)}
	for _, r := range rows {
		if _, ok := old[r.key]; ok && moved[ids[r.key]] && !slices.Contains(changed, r) {
			out.Replaced++
		}
	}
	out.Unchanged = len(rows) - out.Created - out.Replaced
	return out, nil
}

func (g *generation) locked(ctx context.Context, tx pgx.Tx, rows []*row) (map[string]stored, error) {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.key
	}
	found, err := tx.Query(ctx, fmt.Sprintf("SELECT key, id, digest FROM doc_%d WHERE key = ANY($1) ORDER BY key FOR UPDATE", g.id), keys)
	if err != nil {
		return nil, err
	}
	out := map[string]stored{}
	var key string
	var s stored
	_, err = pgx.ForEachRow(found, []any{&key, &s.id, &s.digest}, func() error {
		out[key] = stored{s.id, slices.Clone(s.digest)}
		return nil
	})
	return out, err
}

func (g *generation) insert(ctx context.Context, tx pgx.Tx, rows []*row) (map[string]int64, error) {
	out := make(map[string]int64, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(fmt.Sprintf(`INSERT INTO doc_%d (key, digest, lens, tags, numbers, refs) VALUES ($1, $2, $3, $4, $5::text[]::numeric[], $6)
			ON CONFLICT (key) DO NOTHING RETURNING id`, g.id), r.key, r.digest, r.lens, r.tags, r.numbers, r.refs).QueryRow(func(row pgx.Row) error {
			var id int64
			err := row.Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			out[r.key] = id
			return err
		})
	}
	return out, tx.SendBatch(ctx, b).Close()
}

// replace removes what hangs on the old documents and writes the new ones in their place.
func (g *generation) replace(ctx context.Context, tx pgx.Tx, rows []*row, ids map[string]int64) error {
	if len(rows) == 0 {
		return nil
	}
	byID := make(map[int64]*row, len(rows))
	list := make([]int64, len(rows))
	for i, r := range rows {
		list[i] = ids[r.key]
		byID[list[i]] = r
	}
	var other []int64
	err := g.clear(ctx, tx, list, func(id int64, source []byte) error {
		var d gen.Document
		if err := d.UnmarshalJSON(source); err != nil {
			return err
		}
		if !sameTexts(d.Texts, byID[id].texts) {
			other = append(other, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	b := &pgx.Batch{}
	for _, r := range rows {
		b.Queue(fmt.Sprintf(`UPDATE doc_%d SET digest = $2, put_at = now(), lens = $3, tags = $4, numbers = $5::text[]::numeric[], refs = $6 WHERE id = $1`, g.id),
			ids[r.key], r.digest, r.lens, r.tags, r.numbers, r.refs)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	return g.dropVectors(ctx, tx, other)
}

// clear removes the body, postings and completions of documents; seen gets the source of each before.
func (g *generation) clear(ctx context.Context, tx pgx.Tx, ids []int64, seen func(id int64, source []byte) error) error {
	rows, err := tx.Query(ctx, fmt.Sprintf("DELETE FROM body_%d WHERE doc = ANY($1) RETURNING doc, source, terms", g.id), ids)
	if err != nil {
		return err
	}
	var terms []string
	var docs []int64
	var id int64
	var source []byte
	var fields []string
	_, err = pgx.ForEachRow(rows, []any{&id, &source, &fields}, func() error {
		have := map[string]bool{}
		for _, f := range fields {
			for t := range strings.FieldsSeq(f) {
				if !have[t] {
					have[t] = true
					terms, docs = append(terms, t), append(docs, id)
				}
			}
		}
		if seen == nil {
			return nil
		}
		return seen(id, source)
	})
	if err != nil {
		return err
	}
	for len(docs) > 0 {
		n := min(len(docs), 50_000)
		if _, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM posting_%d p USING unnest($1::text[], $2::bigint[]) x (term, doc) WHERE p.term = x.term AND p.doc = x.doc`, g.id), terms[:n], docs[:n]); err != nil {
			return err
		}
		terms, docs = terms[n:], docs[n:]
	}
	_, err = tx.Exec(ctx, fmt.Sprintf("DELETE FROM completion_%d WHERE doc = ANY($1)", g.id), ids)
	return err
}

func (g *generation) fill(ctx context.Context, tx pgx.Tx, rows []*row, ids map[string]int64) error {
	var bodies, postings, completions [][]any
	for _, r := range rows {
		id := ids[r.key]
		bodies = append(bodies, []any{id, r.source, r.terms})
		for _, p := range r.postings {
			postings = append(postings, []any{p.term, id, p.field, p.tf})
		}
		for _, c := range r.completions {
			completions = append(completions, []any{c.key, id, c.text, c.weight})
		}
	}
	for _, t := range []struct {
		name    string
		columns []string
		rows    [][]any
	}{
		{"body", []string{"doc", "source", "terms"}, bodies},
		{"posting", []string{"term", "doc", "field", "tf"}, postings},
		{"completion", []string{"key", "doc", "text", "weight"}, completions},
	} {
		if len(t.rows) == 0 {
			continue
		}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{fmt.Sprintf("%s_%d", t.name, g.id)}, t.columns, pgx.CopyFromRows(t.rows)); err != nil {
			return err
		}
	}
	return nil
}

// setVectors says of which documents the vector is another one now.
func (g *generation) setVectors(ctx context.Context, tx pgx.Tx, vectors map[int64][]float32) (map[int64]bool, error) {
	moved := map[int64]bool{}
	if len(vectors) == 0 {
		return moved, nil
	}
	b := &pgx.Batch{}
	for id, v := range vectors {
		b.Queue(fmt.Sprintf(`INSERT INTO vector_%d AS v (doc, embedding) VALUES ($1, $2::real[]::%s) ON CONFLICT (doc) DO UPDATE SET embedding = excluded.embedding
			WHERE v.embedding <> excluded.embedding`, g.id, vectorType(g.settings.Vector.Value)), id, v).Exec(func(c pgconn.CommandTag) error {
			if c.RowsAffected() > 0 {
				moved[id] = true
			}
			return nil
		})
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(moved))
	for id := range moved {
		ids = append(ids, id)
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("UPDATE doc_%d SET has_vector = true, put_at = now() WHERE id = ANY($1)", g.id), ids)
	return moved, err
}

func (g *generation) dropVectors(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if !g.settings.Vector.Set || len(ids) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM vector_%d WHERE doc = ANY($1)", g.id), ids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("UPDATE doc_%d SET has_vector = false WHERE id = ANY($1)", g.id), ids)
	return err
}

func (s *Store) PutVectors(ctx context.Context, req *gen.PutVectorsRequest) (*gen.PutVectorsResult, error) {
	keys := make([]string, len(req.Vectors))
	for i, v := range req.Vectors {
		keys[i] = string(v.Key)
	}
	if dup, ok := repeated(keys); ok {
		return nil, invalid("the key %q comes twice", dup)
	}
	var out *gen.PutVectorsResult
	err := s.write(ctx, req.Index, lockShared, func(tx pgx.Tx, gs []*generation) error {
		for _, v := range req.Vectors {
			if err := checkVector(string(v.Key), req.Model, v.Values, gs); err != nil {
				return err
			}
		}
		found := map[string]bool{}
		for _, g := range gs {
			if g.settings.Vector.Value.Model != req.Model {
				continue
			}
			rows := make([]*row, len(keys))
			for i, k := range keys {
				rows[i] = &row{key: k}
			}
			have, err := g.locked(ctx, tx, rows)
			if err != nil {
				return err
			}
			vectors := map[int64][]float32{}
			for _, v := range req.Vectors {
				if o, ok := have[string(v.Key)]; ok {
					found[string(v.Key)] = true
					vectors[o.id] = v.Values
				}
			}
			if _, err := g.setVectors(ctx, tx, vectors); err != nil {
				return err
			}
		}
		out = &gen.PutVectorsResult{Set: len(found), Unknown: []gen.Key{}}
		for _, k := range keys {
			if !found[k] {
				out.Unknown = append(out.Unknown, gen.Key(k))
			}
		}
		return nil
	})
	return out, err
}

func vectorType(v gen.VectorSettings) string {
	if half(v) {
		return fmt.Sprintf("halfvec(%d)", v.Dimensions)
	}
	return fmt.Sprintf("vector(%d)", v.Dimensions)
}
