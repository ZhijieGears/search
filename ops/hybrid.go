package ops

import (
	"cmp"
	"context"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

// The constant of reciprocal rank fusion (Cormack, Clarke and Büttcher 2009, https://doi.org/10.1145/1571941.1572114).
const rankConstant = 60

type fused struct {
	doc int64
	hit gen.HybridHit
}

func (s *Store) SearchHybrid(ctx context.Context, req *gen.SearchHybridRequest) (*gen.HybridHits, error) {
	out := &gen.HybridHits{}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		depth := req.Candidates.Or(100)
		q, err := s.textQuery(ctx, g, &req.Query, &req.Filter)
		if err != nil {
			return err
		}
		words, err := q.run(ctx, tx, 0, depth, nil)
		if err != nil {
			return err
		}
		near, exact, err := s.nearest(ctx, tx, g, req.Vector, &req.Filter, depth, false)
		if err != nil {
			return err
		}
		out.Exact = exact
		all := fuse(words.hits, near, req.Fusion.Value)
		all = all[min(req.Offset.Value, len(all)):]
		all = all[:min(req.Limit.Or(10), len(all))]
		ids := make([]int64, len(all))
		for i, f := range all {
			ids[i] = f.doc
		}
		marks, err := s.marker(g, q, words, req.Highlight)
		if err != nil {
			return err
		}
		docs, err := g.contents(ctx, tx, ids, req.Include, marks != nil)
		if err != nil {
			return err
		}
		out.Hits = make([]gen.HybridHit, len(all))
		for i, f := range all {
			h := &out.Hits[i]
			*h = f.hit
			if err := marks.mark(ctx, docs[f.doc], &h.Highlights); err != nil {
				return err
			}
			include(docs[f.doc], req.Include, &h.Content)
		}
		return nil
	})
	return out, err
}

func fuse(words []textHit, near []vectorHit, f gen.Fusion) []*fused {
	wt, wv := f.TextWeight.Or(1), f.VectorWeight.Or(1)
	byScore := f.Method.Value == gen.FusionMethodScore
	// The share of a candidate between the least and the greatest; candidates that are all alike count in full.
	share := func(x, least, greatest float64) float64 {
		if greatest == least {
			return 1
		}
		return (x - least) / (greatest - least)
	}
	docs := map[int64]*fused{}
	at := func(doc int64, key gen.Key) *fused {
		if docs[doc] == nil {
			docs[doc] = &fused{doc: doc, hit: gen.HybridHit{Key: key}}
		}
		return docs[doc]
	}
	for i, h := range words {
		d := at(h.doc, h.key)
		d.hit.TextRank.SetTo(i + 1)
		d.hit.TextScore.SetTo(h.score)
		if byScore {
			d.hit.Score += wt * share(h.score, words[len(words)-1].score, words[0].score)
		} else {
			d.hit.Score += wt / float64(rankConstant+i+1)
		}
	}
	for i, h := range near {
		d := at(h.doc, h.key)
		d.hit.VectorRank.SetTo(i + 1)
		d.hit.Distance.SetTo(h.distance)
		if byScore {
			d.hit.Score += wv * share(-h.distance, -near[len(near)-1].distance, -near[0].distance)
		} else {
			d.hit.Score += wv / float64(rankConstant+i+1)
		}
	}
	out := make([]*fused, 0, len(docs))
	for _, d := range docs {
		d.hit.Score = math.Round(d.hit.Score*1e9) / 1e9
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *fused) int {
		return cmp.Or(cmp.Compare(b.hit.Score, a.hit.Score), cmp.Compare(a.hit.Key, b.hit.Key))
	})
	return out
}
