package ops

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

func (s *Store) DeleteDocuments(ctx context.Context, req *gen.DeleteDocumentsRequest) (*gen.Deleted, error) {
	if len(req.Keys) == 0 && len(req.References) == 0 {
		return nil, invalid("keys or references say what to delete")
	}
	for _, v := range append(texts(req.Keys), texts(req.References)...) {
		if err := storable(v); err != nil {
			return nil, err
		}
	}
	out := &gen.Deleted{}
	err := s.write(ctx, req.Index, lockShared, func(tx pgx.Tx, gs []*generation) error {
		for i, g := range gs {
			n, err := g.remove(ctx, tx, texts(req.Keys), texts(req.References))
			if err != nil {
				return err
			}
			if i == 0 {
				out.Deleted = n
			}
		}
		return nil
	})
	return out, err
}

func (g *generation) remove(ctx context.Context, tx pgx.Tx, keys, refs []string) (int64, error) {
	if keys == nil {
		keys = []string{}
	}
	if refs == nil {
		refs = []string{}
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT id FROM doc_%d WHERE key = ANY($1) OR id IN (SELECT b.doc FROM unnest($2::text[]) r JOIN body_%d b ON b.refs @> ARRAY[r])
		ORDER BY key FOR UPDATE`, g.id, g.id), keys, refs)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return 0, err
	}
	for some := range slices.Chunk(ids, 1000) {
		if _, err := g.clear(ctx, tx, some); err != nil {
			return 0, err
		}
		if err := g.dropVectors(ctx, tx, some); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("DELETE FROM doc_%d WHERE id = ANY($1)", g.id), some); err != nil {
			return 0, err
		}
	}
	return int64(len(ids)), nil
}

func (s *Store) ListDocuments(ctx context.Context, req *gen.ListDocumentsRequest) (*gen.DocumentList, error) {
	out := &gen.DocumentList{}
	limit := req.Limit.Or(1000)
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		if req.Rebuild.Value {
			gs, err := generations(ctx, tx, req.Index)
			if err != nil {
				return err
			}
			if len(gs) < 2 {
				return noRebuild(req.Index)
			}
			g = gs[1]
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT d.key, b.put_at FROM doc_%d d JOIN body_%d b ON b.doc = d.id WHERE d.key > $1 AND NOT (d.has_vector AND $2) ORDER BY d.key LIMIT $3`, g.id, g.id),
			string(req.After.Value), req.MissingVector.Value, limit+1)
		if err != nil {
			return err
		}
		out.Documents, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (d gen.ListedDocument, err error) {
			err = r.Scan(&d.Key, &d.PutAt)
			d.PutAt = d.PutAt.UTC()
			return d, err
		})
		return err
	})
	if err == nil && len(out.Documents) > limit {
		out.Documents = out.Documents[:limit]
		out.Next.SetTo(out.Documents[limit-1].Key)
	}
	return out, err
}
