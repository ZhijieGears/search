package ops

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

func noRebuild(index gen.Name) error {
	return conflict(CodeNoRebuild, "the index %s is not being rebuilt", index)
}

func (s *Store) StartRebuild(ctx context.Context, req *gen.StartRebuildRequest) (*gen.Index, error) {
	settings := req.Settings.Value
	if req.Settings.Set {
		if err := checkSettings(&settings); err != nil {
			return nil, err
		}
	}
	if err := s.sweep(ctx, req.Index); err != nil {
		return nil, err
	}
	err := s.write(ctx, req.Index, lockExclusive, func(tx pgx.Tx, gs []*generation) error {
		if len(gs) > 1 {
			return conflict(CodeRebuildRunning, "the index %s is being rebuilt; switchIndex or cancelRebuild ends that", req.Index)
		}
		if !req.Settings.Set {
			settings = gs[0].settings
		}
		return newGeneration(ctx, tx, req.Index, building, &settings)
	})
	if err != nil {
		return nil, err
	}
	return s.index(ctx, req.Index)
}

// remaining counts the documents that the rebuild has not got yet. Those beyond copied_to that were put since it
// began are in it already.
func remaining(ctx context.Context, tx pgx.Tx, gs []*generation) (n int64, err error) {
	err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM doc_%d d WHERE d.id > $1 AND NOT EXISTS (SELECT FROM doc_%d n WHERE n.key = d.key)`, gs[0].id, gs[1].id), gs[1].copiedTo).Scan(&n)
	return n, err
}

type source struct {
	id       int64
	digest   []byte
	document gen.Document
}

func (s *Store) AdvanceRebuild(ctx context.Context, req *gen.AdvanceRebuildRequest) (*gen.RebuildProgress, error) {
	out := &gen.RebuildProgress{}
	limit := req.Documents.Or(1000)
	for done := 0; done < limit; {
		n, err := s.copySome(ctx, req.Index, min(limit-done, 1000))
		if err != nil {
			return nil, err
		}
		done += n.read
		out.Copied += n.copied
		if n.read == 0 {
			break
		}
	}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, _ *generation) error {
		gs, err := generations(ctx, tx, req.Index)
		if err != nil {
			return err
		}
		if len(gs) < 2 {
			return noRebuild(req.Index)
		}
		out.Remaining, err = remaining(ctx, tx, gs)
		return err
	})
	return out, err
}

type copied struct {
	read   int
	copied int64
}

func (s *Store) copySome(ctx context.Context, index gen.Name, limit int) (copied, error) {
	var sources []source
	var rows []*row
	var out copied
	prepare := func(gs []*generation) error {
		if len(gs) < 2 {
			return noRebuild(index)
		}
		var err error
		if sources, err = s.sources(ctx, gs, limit); err != nil {
			return err
		}
		docs := make([]gen.Document, len(sources))
		for i, d := range sources {
			docs[i] = d.document
		}
		rows, err = gs[1].rows(ctx, s.lexical, docs)
		return err
	}
	err := s.prepared(ctx, index, prepare, func(tx pgx.Tx, gs []*generation) error {
		out = copied{read: len(sources)}
		if len(sources) == 0 {
			return nil
		}
		// What changed since it was read has been put into the rebuild as well, what is gone stays out.
		ids, digests := make([]int64, len(sources)), make([][]byte, len(sources))
		for i, d := range sources {
			ids[i], digests[i] = d.id, d.digest
		}
		same, err := tx.Query(ctx, fmt.Sprintf(`SELECT d.key FROM doc_%d d JOIN unnest($1::bigint[], $2::bytea[]) x (id, digest) ON d.id = x.id AND d.digest = x.digest
			ORDER BY d.key FOR SHARE OF d`, gs[0].id), ids, digests)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(same, pgx.RowTo[string])
		if err != nil {
			return err
		}
		keep := make(map[string]bool, len(keys))
		for _, k := range keys {
			keep[k] = true
		}
		fresh := make([]*row, 0, len(rows))
		for _, r := range rows {
			if keep[r.key] {
				fresh = append(fresh, r)
			}
		}
		withVector, err := vectorsToCopy(ctx, tx, gs, keys)
		if err != nil {
			return err
		}
		for _, r := range fresh {
			r.hasVector = withVector[r.key]
		}
		made, err := gs[1].insert(ctx, tx, fresh)
		if err != nil {
			return err
		}
		placed := make([]*row, 0, len(made))
		for _, r := range fresh {
			if _, ok := made[r.key]; ok {
				placed = append(placed, r)
			}
		}
		if err := gs[1].fill(ctx, tx, placed, made); err != nil {
			return err
		}
		if err := copyVectors(ctx, tx, gs, made); err != nil {
			return err
		}
		if err := gs[1].flush(ctx, tx); err != nil {
			return err
		}
		out.copied = int64(len(made))
		_, err = tx.Exec(ctx, "UPDATE generation SET copied_to = greatest(copied_to, $2) WHERE id = $1", gs[1].id, ids[len(ids)-1])
		return err
	})
	return out, err
}

func (s *Store) sources(ctx context.Context, gs []*generation, limit int) ([]source, error) {
	var out []source
	err := again(ctx, func() error {
		rows, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT d.id, d.digest, b.source FROM doc_%d d JOIN body_%d b ON b.doc = d.id WHERE d.id > $1 ORDER BY d.id LIMIT $2`, gs[0].id, gs[0].id), gs[1].copiedTo, limit)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (d source, err error) {
			var b []byte
			if err := r.Scan(&d.id, &d.digest, &b); err != nil {
				return d, err
			}
			return d, d.document.UnmarshalJSON(b)
		})
		return err
	})
	return out, err
}

func sameVectors(gs []*generation) bool {
	a, b := gs[0].settings.Vector, gs[1].settings.Vector
	return a.Set && b.Set && a.Value.Model == b.Value.Model && a.Value.Dimensions == b.Value.Dimensions
}

func vectorsToCopy(ctx context.Context, tx pgx.Tx, gs []*generation, keys []string) (map[string]bool, error) {
	out := map[string]bool{}
	if !sameVectors(gs) {
		return out, nil
	}
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT key FROM doc_%d WHERE key = ANY($1) AND has_vector", gs[0].id), keys)
	if err != nil {
		return nil, err
	}
	have, err := pgx.CollectRows(rows, pgx.RowTo[string])
	for _, k := range have {
		out[k] = true
	}
	return out, err
}

func copyVectors(ctx context.Context, tx pgx.Tx, gs []*generation, made map[string]int64) error {
	if !sameVectors(gs) {
		return nil
	}
	ids := slices.Collect(maps.Values(made))
	_, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO vector_%d (doc, embedding) SELECT n.id, v.embedding::%s FROM doc_%d n JOIN doc_%d d ON d.key = n.key JOIN vector_%d v ON v.doc = d.id
		WHERE n.id = ANY($1)`, gs[1].id, vectorType(gs[1].settings.Vector.Value), gs[1].id, gs[0].id, gs[0].id), ids)
	return err
}

func (s *Store) SwitchIndex(ctx context.Context, req *gen.SwitchIndexRequest) (*gen.Index, error) {
	err := s.write(ctx, req.Index, lockExclusive, func(tx pgx.Tx, gs []*generation) error {
		if len(gs) < 2 {
			return unswept(ctx, tx, req.Index)
		}
		n, err := remaining(ctx, tx, gs)
		if err != nil {
			return err
		}
		if n > 0 {
			return conflict(CodeRebuildIncomplete, "%d documents are left to copy with advanceRebuild", n)
		}
		if gs[0].settings.Vector.Set && gs[1].settings.Vector.Set && !req.AcceptMissingVectors.Value {
			err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM doc_%d n JOIN doc_%d d ON d.key = n.key WHERE NOT n.has_vector AND d.has_vector`, gs[1].id, gs[0].id)).Scan(&n)
			if err != nil {
				return err
			}
			if n > 0 {
				return conflict(CodeRebuildIncomplete, "%d documents have no vector of the model %s yet", n, gs[1].settings.Vector.Value.Model)
			}
		}
		if err := setState(ctx, tx, gs[0], retired); err != nil {
			return err
		}
		return setState(ctx, tx, gs[1], serving)
	})
	if err != nil {
		return nil, err
	}
	if err := s.sweep(ctx, req.Index); err != nil {
		return nil, err
	}
	return s.index(ctx, req.Index)
}

func (s *Store) CancelRebuild(ctx context.Context, req *gen.IndexRequest) (*gen.Index, error) {
	err := s.write(ctx, req.Index, lockExclusive, func(tx pgx.Tx, gs []*generation) error {
		if len(gs) < 2 {
			return unswept(ctx, tx, req.Index)
		}
		return setState(ctx, tx, gs[1], retired)
	})
	if err != nil {
		return nil, err
	}
	if err := s.sweep(ctx, req.Index); err != nil {
		return nil, err
	}
	return s.index(ctx, req.Index)
}

// unswept lets a call be repeated that changed the state and then could not drop the tables.
func unswept(ctx context.Context, tx pgx.Tx, index gen.Name) error {
	var left bool
	err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT FROM search_index i JOIN generation g ON g.index_id = i.id WHERE i.name = $1 AND g.state = 'retired')", string(index)).Scan(&left)
	if err == nil && !left {
		err = noRebuild(index)
	}
	return err
}

func setState(ctx context.Context, tx pgx.Tx, g *generation, state string) error {
	_, err := tx.Exec(ctx, "UPDATE generation SET state = $2 WHERE id = $1", g.id, state)
	return err
}

// sweep drops the tables of retired generations. It is a transaction of its own after the switch has committed: the
// drop waits for the searches still reading them, and new ones already read the other generation.
func (s *Store) sweep(ctx context.Context, index gen.Name) error {
	return again(ctx, func() error {
		_, err := s.pool.Exec(ctx, `WITH gone AS (DELETE FROM generation g USING search_index i WHERE g.index_id = i.id AND i.name = $1 AND g.state = 'retired' RETURNING g.id)
			SELECT drop_generation(id) FROM gone`, string(index))
		return err
	})
}
