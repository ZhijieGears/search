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
		q, err := s.textQuery(ctx, tx, g, &req.Query, &req.Filter)
		if err != nil {
			return err
		}
		near, exact, err := s.nearest(ctx, tx, g, req.Vector, &req.Filter, depth, false)
		if err != nil {
			return err
		}
		byScore := req.Fusion.Value.Method.Value == gen.FusionMethodScore
		var ids []int64
		if byScore {
			for _, h := range near {
				ids = append(ids, h.doc)
			}
		}
		words, err := q.run(ctx, tx, 0, depth, nil, ids)
		if err != nil {
			return err
		}
		out.Exact = exact
		c := newCandidates(words.hits, near)
		if byScore {
			if err := c.fill(ctx, tx, g, req.Vector, words.asked); err != nil {
				return err
			}
		}
		all := c.fuse(req.Fusion.Value, g.settings.Vector.Value.Distance)
		all = all[min(req.Offset.Value, len(all)):]
		all = all[:min(req.Limit.Or(10), len(all))]
		ids = make([]int64, len(all))
		for i, f := range all {
			ids[i] = f.doc
		}
		marks, err := s.marker(g, q, req.Highlight)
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

type candidates map[int64]*fused

func newCandidates(words []textHit, near []vectorHit) candidates {
	c := candidates{}
	at := func(doc int64, key gen.Key) *gen.HybridHit {
		if c[doc] == nil {
			c[doc] = &fused{doc: doc, hit: gen.HybridHit{Key: key}}
		}
		return &c[doc].hit
	}
	for i, h := range words {
		d := at(h.doc, h.key)
		d.TextRank.SetTo(i + 1)
		d.TextScore.SetTo(h.score)
	}
	for i, h := range near {
		d := at(h.doc, h.key)
		d.VectorRank.SetTo(i + 1)
		d.Distance.SetTo(h.distance)
	}
	return c
}

// fill gives the candidates of one search what the other says of them. On the 799 English questions of MIRACL that
// raised the recall of the first 100 from 0.83 to 0.88 (bench/results/2026-12-14-relevance/fusion.txt); for the fusion by
// rank it did nothing.
func (c candidates) fill(ctx context.Context, tx pgx.Tx, g *generation, v gen.Vector, scores map[int64]float64) error {
	var far []int64
	for id, f := range c {
		if s, ok := scores[id]; ok {
			f.hit.TextScore.SetTo(s)
		}
		if !f.hit.Distance.Set {
			far = append(far, id)
		}
	}
	distances, err := g.distances(ctx, tx, v, far)
	for id, d := range distances {
		c[id].hit.Distance.SetTo(d)
	}
	return err
}

// The greatest cosine distance, of opposite vectors: <=> is 1 - cosine similarity (pgvector 1.0.0).
const opposite = 2

// fuse brings a score to its share of the way from the least possible to the greatest candidate's. Where there is no least
// possible, for the other distances, it is that of the farthest candidate. Bruch, Gai and Ingber (2023,
// https://doi.org/10.1145/3596512) recommend the theoretical minimum.
func (c candidates) fuse(f gen.Fusion, distance gen.VectorSettingsDistance) []*fused {
	wt, wv := f.TextWeight.Or(1), f.VectorWeight.Or(1)
	best, nearest, farthest := 0.0, math.Inf(1), math.Inf(-1)
	for _, d := range c {
		best = max(best, d.hit.TextScore.Value)
		if x, ok := d.hit.Distance.Get(); ok {
			nearest, farthest = min(nearest, x), max(farthest, x)
		}
	}
	if distance == gen.VectorSettingsDistanceCosine {
		farthest = opposite
	}
	out := make([]*fused, 0, len(c))
	for _, d := range c {
		h := &d.hit
		if f.Method.Value != gen.FusionMethodScore {
			if h.TextRank.Set {
				h.Score += wt / float64(rankConstant+h.TextRank.Value)
			}
			if h.VectorRank.Set {
				h.Score += wv / float64(rankConstant+h.VectorRank.Value)
			}
		} else {
			if best > 0 {
				h.Score += wt * h.TextScore.Value / best
			}
			if x, ok := h.Distance.Get(); ok {
				share := 1.0
				if farthest > nearest {
					share = (farthest - x) / (farthest - nearest)
				}
				h.Score += wv * share
			}
		}
		h.Score = math.Round(h.Score*1e9) / 1e9
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *fused) int {
		return cmp.Or(cmp.Compare(b.hit.Score, a.hit.Score), cmp.Compare(a.hit.Key, b.hit.Key))
	})
	return out
}
