package ops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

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
	id        int64
	digest    []byte
	hasVector bool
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
		maps.Copy(ids, made)
		if len(made) == len(missing) {
			break
		}
		// Another writer made some of them in the meantime and has committed.
		left = slices.DeleteFunc(missing, func(r *row) bool { _, ok := made[r.key]; return ok })
		more, err := g.locked(ctx, tx, left)
		if err != nil {
			return nil, err
		}
		maps.Copy(old, more)
	}
	var changed, same, fresh []*row
	for _, r := range rows {
		o, ok := old[r.key]
		if !ok {
			fresh = append(fresh, r)
			continue
		}
		if ids[r.key] = o.id; string(o.digest) != string(r.digest) {
			changed = append(changed, r)
		} else {
			same = append(same, r)
		}
	}
	if err := g.replace(ctx, tx, changed, ids, old); err != nil {
		return nil, err
	}
	if err := g.fill(ctx, tx, slices.Concat(fresh, changed), ids); err != nil {
		return nil, err
	}
	if _, err := g.setVectors(ctx, tx, vectorsOf(slices.Concat(fresh, changed), ids)); err != nil {
		return nil, err
	}
	moved, err := g.moveVectors(ctx, tx, vectorsOf(same, ids))
	if err != nil {
		return nil, err
	}
	if len(fresh)+len(changed) > 0 {
		if err := g.flush(ctx, tx); err != nil {
			return nil, err
		}
	}
	return &gen.PutResult{Created: len(fresh), Replaced: len(changed) + moved, Unchanged: len(same) - moved}, nil
}

func vectorsOf(rows []*row, ids map[string]int64) map[int64][]float32 {
	out := map[int64][]float32{}
	for _, r := range rows {
		if r.vector != nil {
			out[ids[r.key]] = r.vector
		}
	}
	return out
}

func (g *generation) flush(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "SELECT flush_words($1)", g.id)
	return err
}

func (g *generation) locked(ctx context.Context, tx pgx.Tx, rows []*row) (map[string]stored, error) {
	keys := make([]string, len(rows))
	for i, r := range rows {
		keys[i] = r.key
	}
	found, err := tx.Query(ctx, fmt.Sprintf("SELECT key, id, digest, has_vector FROM doc_%d WHERE key = ANY($1) ORDER BY key FOR UPDATE", g.id), keys)
	if err != nil {
		return nil, err
	}
	out := map[string]stored{}
	var key string
	var s stored
	_, err = pgx.ForEachRow(found, []any{&key, &s.id, &s.digest, &s.hasVector}, func() error {
		out[key] = stored{s.id, slices.Clone(s.digest), s.hasVector}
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
		b.Queue(fmt.Sprintf(`INSERT INTO doc_%d (key, digest, has_vector, lens, tags, numbers, refs)
			VALUES ($1, $2, $3, $4, $5, $6::text[]::numeric[], $7) ON CONFLICT (key) DO NOTHING RETURNING id`, g.id),
			r.key, r.digest, r.hasVector, r.lens, r.tags, r.numbers, r.refs).QueryRow(func(row pgx.Row) error {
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
func (g *generation) replace(ctx context.Context, tx pgx.Tx, rows []*row, ids map[string]int64, old map[string]stored) error {
	if len(rows) == 0 {
		return nil
	}
	list := make([]int64, len(rows))
	for i, r := range rows {
		list[i] = ids[r.key]
	}
	before, err := g.clear(ctx, tx, list)
	if err != nil {
		return err
	}
	var lost []int64
	b := &pgx.Batch{}
	for _, r := range rows {
		id := ids[r.key]
		var d gen.Document
		if err := d.UnmarshalJSON(before[id]); err != nil {
			return err
		}
		keeps := old[r.key].hasVector && sameTexts(d.Texts, r.texts)
		if r.vector == nil && !keeps {
			lost = append(lost, id)
		}
		b.Queue(fmt.Sprintf(`UPDATE doc_%d SET digest = $2, put_at = now(), has_vector = $3, lens = $4, tags = $5, numbers = $6::text[]::numeric[], refs = $7
			WHERE id = $1`, g.id), id, r.digest, r.vector != nil || keeps, r.lens, r.tags, r.numbers, r.refs)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return err
	}
	return g.dropVectors(ctx, tx, lost)
}

// clear removes the words, the body and the completions of documents and gives the sources they had.
func (g *generation) clear(ctx context.Context, tx pgx.Tx, ids []int64) (map[int64][]byte, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf("DELETE FROM body_%d WHERE doc = ANY($1) RETURNING doc, source", g.id), ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]byte, len(ids))
	var id int64
	var source []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &source}, func() error {
		out[id] = slices.Clone(source)
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, t := range []string{"word", "completion"} {
		if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM %s_%d WHERE doc = ANY($1)", t, g.id), ids); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (g *generation) fill(ctx context.Context, tx pgx.Tx, rows []*row, ids map[string]int64) error {
	var bodies, completions [][]any
	words := &pgx.Batch{}
	for _, r := range rows {
		id := ids[r.key]
		words.Queue(fmt.Sprintf("INSERT INTO word_%d (doc, words) VALUES ($1, array_to_tsvector($2::text[]))", g.id), id, r.words)
		bodies = append(bodies, []any{id, r.source, r.terms})
		for _, c := range r.completions {
			completions = append(completions, []any{c.key, id, c.text, c.weight})
		}
	}
	if err := tx.SendBatch(ctx, words).Close(); err != nil {
		return err
	}
	for _, t := range []struct {
		name    string
		columns []string
		rows    [][]any
	}{
		{"body", []string{"doc", "source", "terms"}, bodies},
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

// setVectors gives the documents whose vector is another one now.
func (g *generation) setVectors(ctx context.Context, tx pgx.Tx, vectors map[int64][]float32) ([]int64, error) {
	if len(vectors) == 0 {
		return nil, nil
	}
	var moved []int64
	b := &pgx.Batch{}
	for id, v := range vectors {
		b.Queue(fmt.Sprintf(`INSERT INTO vector_%d AS v (doc, embedding) VALUES ($1, $2::real[]::%s) ON CONFLICT (doc) DO UPDATE SET embedding = excluded.embedding
			WHERE v.embedding <> excluded.embedding`, g.id, vectorType(g.settings.Vector.Value)), id, v).Exec(func(c pgconn.CommandTag) error {
			if c.RowsAffected() > 0 {
				moved = append(moved, id)
			}
			return nil
		})
	}
	return moved, tx.SendBatch(ctx, b).Close()
}

// moveVectors sets the vectors of documents that stay as they are otherwise, and says how many are others now.
func (g *generation) moveVectors(ctx context.Context, tx pgx.Tx, vectors map[int64][]float32) (int, error) {
	moved, err := g.setVectors(ctx, tx, vectors)
	if err != nil || len(moved) == 0 {
		return 0, err
	}
	_, err = tx.Exec(ctx, fmt.Sprintf("UPDATE doc_%d SET has_vector = true, put_at = now() WHERE id = ANY($1)", g.id), moved)
	return len(moved), err
}

func (g *generation) dropVectors(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if !g.settings.Vector.Set || len(ids) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM vector_%d WHERE doc = ANY($1)", g.id), ids)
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
			if _, err := g.moveVectors(ctx, tx, vectors); err != nil {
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
