package main

import (
	"cmp"
	"math"
	"slices"
)

const model = "example@1"

var kinds = []string{"cosine", "inner_product", "l2"}

func direction(d *dice) []float64 {
	v := make([]float64, 5)
	for i := range v {
		v[i] = float64(d.roll(65)-32) / 8
	}
	v[4] = float64(1+d.roll(8)) / 8
	return v
}

func vectors(s *suite) {
	docs := makeLibrary()
	d := dice(7)
	for i, doc := range docs {
		if i%7 != 3 {
			doc.vector = direction(&d)
		}
	}
	docs[11].vector = docs[12].vector
	filters := []object{{"name": "shelf", "type": "keyword", "facet": true}, {"name": "reader", "type": "keyword"}, {"name": "price", "type": "number"}, {"name": "added", "type": "time"}}
	for i, kind := range kinds {
		settings := object{"model": model, "dimensions": 5, "distance": kind}
		if i == 2 {
			settings["precision"] = "full"
		}
		s.fixtures["points-"+kind] = []object{
			step("createIndex", object{"index": "points-" + kind, "settings": object{"languages": []string{"en"}, "text_fields": []string{"title", "body"}, "filter_fields": filters, "vector": settings}}),
			put("points-"+kind, docs, libraryFields, model),
		}
	}
	for _, kind := range kinds {
		for _, c := range []struct {
			note  string
			c     condition
			limit int
		}{
			{"everything", all(), 10},
			{"under a filter", in("reader", "bo", "eli"), 5},
			{"fewer than asked for are let through", all(in("reader", "bo"), in("shelf", "a", "b")), 50},
			{"nothing let through", either(), 10},
		} {
			v := direction(&d)
			r := object{"index": "points-" + kind, "vector": object{"model": model, "values": v}, "filter": c.c.request, "limit": c.limit}
			s.expect("searchVectors", kind+": "+c.note, "points-"+kind, nil, r, object{"hits": hitsOf(nearest(docs, kind, v, c.c, c.limit)), "exact": true})
		}
		v := docs[20].vector
		near := nearest(docs, kind, v, all(), 8)
		far := (near[4].score + near[5].score) / 2
		s.expect("searchVectors", kind+": not farther than", "points-"+kind, nil, object{
			"index": "points-" + kind, "vector": object{"model": model, "values": v}, "filter": all().request, "max_distance": far, "exact": true,
		}, object{"hits": hitsOf(near[:5]), "exact": true})
	}
	for _, n := range []struct {
		note                     string
		words                    []string
		c                        condition
		offset, limit, depth     int
		score                    bool
		textWeight, vectorWeight float64
		kind                     string
	}{
		{"by rank", []string{"knight", "console"}, all(), 0, 10, 100, false, 1, 1, "cosine"},
		{"by rank, under a filter", []string{"knock", "constable"}, in("reader", "anna", "fay"), 0, 10, 100, false, 1, 1, "cosine"},
		{"by rank, few candidates", []string{"knock", "knit"}, all(), 0, 100, 10, false, 1, 1, "cosine"},
		{"by rank, weighted, page 2", []string{"knock", "knit"}, all(), 5, 5, 20, false, 0.5, 2, "cosine"},
		{"by score", []string{"knight", "console"}, all(), 0, 10, 15, true, 1, 1, "cosine"},
		{"by score, few candidates", []string{"knock", "knit"}, all(), 0, 100, 10, true, 1, 1, "cosine"},
		{"by score, with a distance that has no greatest", []string{"knock", "knit"}, all(), 0, 100, 10, true, 1, 1, "l2"},
		{"by score, weighted", []string{"knave", "kneel"}, in("shelf", "a", "c"), 0, 10, 100, true, 0.3, 0.7, "cosine"},
		{"no words found", []string{"zebra"}, all(), 0, 10, 100, false, 1, 1, "cosine"},
		{"nothing let through", []string{"knave"}, either(), 0, 10, 100, true, 1, 1, "cosine"},
	} {
		v := direction(&d)
		var words []asked
		asks := ""
		for _, w := range n.words {
			t := w
			if w != "zebra" {
				t = stemOf(w)
			}
			words = append(words, asked{terms: []string{t}})
			asks += w + " "
		}
		fusion := object{"text_weight": n.textWeight, "vector_weight": n.vectorWeight}
		if n.score {
			fusion["method"] = "score"
		}
		q := &search{words: words, fields: []string{"title", "body"}, condition: n.c}
		r := object{
			"index": "points-" + n.kind, "query": object{"text": asks}, "vector": object{"model": model, "values": v}, "filter": n.c.request,
			"offset": n.offset, "limit": n.limit, "candidates": n.depth, "fusion": fusion,
		}
		found := text(docs, q)
		s.expect("searchHybrid", n.note, "points-"+n.kind, nil, r, object{"exact": true, "hits": fuse(found, nearest(docs, n.kind, v, n.c, len(docs)), n.kind, n.depth, n.score, n.textWeight, n.vectorWeight, n.offset, n.limit)})
	}
}

func hitsOf(list []scored) []object {
	out := []object{}
	for _, h := range list {
		out = append(out, object{"key": h.doc.key, "distance": h.score, "tolerance": near})
	}
	return out
}

// fuse is reciprocal rank fusion (Cormack, Clarke and Büttcher 2009, https://doi.org/10.1145/1571941.1572114), or
// the sum of the shares of contract/openapi.yaml for the cosine distance. The lists are whole; the first depth of each are the candidates.
func fuse(words, close []scored, kind string, depth int, byScore bool, textWeight, vectorWeight float64, offset, limit int) []object {
	type both struct {
		key   string
		score float64
		out   object
	}
	list := map[*document]*both{}
	for _, of := range [][]scored{words, close} {
		for _, h := range of[:min(len(of), depth)] {
			list[h.doc] = &both{key: h.doc.key, out: object{"key": h.doc.key, "tolerance": near}}
		}
	}
	part := func(of []scored, weight float64, rank, value string, share func(x float64) float64) {
		for i, h := range of {
			b := list[h.doc]
			if b == nil || (!byScore && i >= depth) {
				continue
			}
			b.out[value] = h.score
			if i < depth {
				b.out[rank] = i + 1
			}
			if byScore {
				b.score += weight * share(h.score)
			} else {
				b.score += weight / float64(60+i+1)
			}
		}
	}
	part(words, textWeight, "text_rank", "text_score", func(x float64) float64 { return x / words[0].score })
	farthest := 2.0
	if kind != "cosine" {
		farthest = math.Inf(-1)
		for _, h := range close {
			if list[h.doc] != nil {
				farthest = max(farthest, h.score)
			}
		}
	}
	part(close, vectorWeight, "vector_rank", "distance", func(x float64) float64 { return (farthest - x) / (farthest - close[0].score) })
	var all []*both
	for _, b := range list {
		b.score = rounded(b.score, 1e9)
		b.out["score"] = b.score
		all = append(all, b)
	}
	slices.SortFunc(all, func(a, b *both) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key)) })
	out := []object{}
	for _, b := range all[min(offset, len(all)):min(offset+limit, len(all))] {
		out = append(out, b.out)
	}
	return out
}
