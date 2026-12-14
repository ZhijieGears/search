package main

import (
	"cmp"
	"slices"
)

const model = "example@1"

var kinds = []string{"cosine", "inner_product", "l2"}

// Eighths are exact in binary16, so the reference and the index compare the same numbers.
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
	// Two at the same distance from everything stand in the order of their keys.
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
	}{
		{"by rank", []string{"knight", "console"}, all(), 0, 10, 100, false, 1, 1},
		{"by rank, under a filter", []string{"knock", "constable"}, in("reader", "anna", "fay"), 0, 10, 100, false, 1, 1},
		{"by rank, few candidates", []string{"knock", "knit"}, all(), 0, 100, 10, false, 1, 1},
		{"by rank, weighted, page 2", []string{"knock", "knit"}, all(), 5, 5, 20, false, 0.5, 2},
		{"by score", []string{"knight", "console"}, all(), 0, 10, 15, true, 1, 1},
		{"by score, weighted", []string{"knave", "kneel"}, in("shelf", "a", "c"), 0, 10, 100, true, 0.3, 0.7},
		{"no words found", []string{"zebra"}, all(), 0, 10, 100, false, 1, 1},
		{"nothing let through", []string{"knave"}, either(), 0, 10, 100, true, 1, 1},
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
			"index": "points-cosine", "query": object{"text": asks}, "vector": object{"model": model, "values": v}, "filter": n.c.request,
			"offset": n.offset, "limit": n.limit, "candidates": n.depth, "fusion": fusion,
		}
		found := text(docs, q)
		s.expect("searchHybrid", n.note, "points-cosine", nil, r, object{"exact": true, "hits": fuse(found[:min(len(found), n.depth)],
			nearest(docs, "cosine", v, n.c, n.depth), n.score, n.textWeight, n.vectorWeight, n.offset, n.limit)})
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
// the sum of the scores brought to 0..1.
func fuse(words, near2 []scored, byScore bool, textWeight, vectorWeight float64, offset, limit int) []object {
	type both struct {
		key   string
		score float64
		out   object
	}
	list := map[*document]*both{}
	part := func(of []scored, weight float64, sign float64, rank, value string) {
		for i, h := range of {
			b := list[h.doc]
			if b == nil {
				b = &both{key: h.doc.key, out: object{"key": h.doc.key, "tolerance": near}}
				list[h.doc] = b
			}
			b.out[rank], b.out[value] = i+1, h.score
			if !byScore {
				b.score += weight / float64(60+i+1)
				continue
			}
			least, greatest := sign*of[len(of)-1].score, sign*of[0].score
			if least == greatest {
				b.score += weight
			} else {
				b.score += weight * (sign*h.score - least) / (greatest - least)
			}
		}
	}
	part(words, textWeight, 1, "text_rank", "text_score")
	part(near2, vectorWeight, -1, "vector_rank", "distance")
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
