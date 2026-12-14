package cases

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
)

// The large indexes of the measurements. Their expected answers are found by going through every document, like those of
// tests/make.
const (
	Words   = "bench-words"
	Vectors = "bench-vectors"

	wordDocuments   = 20_000
	vectorDocuments = 20_000
	Dimensions      = 128
	VectorModel     = "bench@1"
)

// Document is a document of a large index.
type Document struct {
	Key    string
	Words  []string
	Groups []string
	Vector []float32
}

func WordDocuments() []Document {
	r := rand.New(rand.NewPCG(1, 1))
	// Words are as frequent as in a language (Zipf's law, exponent 1).
	z := rand.NewZipf(r, 1.1, 8, 60_000)
	out := make([]Document, wordDocuments)
	for i := range out {
		d := Document{Key: fmt.Sprintf("w%05d", i), Groups: groups(r)}
		for range 20 + r.IntN(120) {
			d.Words = append(d.Words, fmt.Sprintf("x%d", z.Uint64()))
		}
		out[i] = d
	}
	return out
}

// groups is what the filters of the measurements let through: each with its share of the documents.
func groups(r *rand.Rand) []string {
	var out []string
	for _, n := range []int{2, 10, 100} {
		if r.IntN(n) == 0 {
			out = append(out, fmt.Sprintf("one in %d", n))
		}
	}
	return out
}

func filters() []any {
	everything := any(map[string]any{"all": []any{}})
	in := func(values ...any) any { return map[string]any{"field": "group", "in": values} }
	crowd := []any{"one in 10"}
	for i := range 2000 {
		crowd = append(crowd, fmt.Sprintf("nobody %d", i))
	}
	return []any{everything, in("one in 2"), in("one in 10"), in("one in 100"), in(crowd...)}
}

func lets(filter any, d *Document) bool {
	f, _ := filter.(map[string]any)
	in, ok := f["in"].([]any)
	return !ok || slices.ContainsFunc(in, func(v any) bool { s, _ := v.(string); return slices.Contains(d.Groups, s) })
}

func wordCases() []map[string]any {
	docs := WordDocuments()
	has := make([]map[string]bool, len(docs))
	for i, d := range docs {
		has[i] = map[string]bool{}
		for _, w := range d.Words {
			has[i][w] = true
		}
	}
	var out []map[string]any
	for _, words := range []string{"x1", "x40", "x900 x2500", "x3 x77 x1200", "x0 x1 x2 x5 x9", "x12 x300 x4000 x801 x66 x7"} {
		for _, f := range filters() {
			total := 0
			groups := map[string]int{}
			for i := range docs {
				if lets(f, &docs[i]) && slices.ContainsFunc(strings.Fields(words), func(w string) bool { return has[i][w] }) {
					total++
					for _, g := range docs[i].Groups {
						groups[g]++
					}
				}
			}
			values := []any{}
			for g, n := range groups {
				values = append(values, map[string]any{"value": g, "count": n})
			}
			slices.SortFunc(values, func(a, b any) int {
				x, y := a.(map[string]any), b.(map[string]any)
				return cmp.Or(cmp.Compare(y["count"].(int), x["count"].(int)), cmp.Compare(x["value"].(string), y["value"].(string)))
			})
			out = append(out, map[string]any{
				"note": words, "request": map[string]any{"index": Words, "query": map[string]any{"text": words}, "filter": f, "facets": []any{map[string]any{"field": "group"}}},
				"total": total, "facets": []any{map[string]any{"field": "group", "values": values}},
			})
		}
	}
	return out
}

// VectorDocuments lie in clusters, as embeddings of texts do.
func VectorDocuments() []Document {
	r := rand.New(rand.NewPCG(2, 2))
	out := make([]Document, vectorDocuments)
	for i := range out {
		out[i] = Document{Key: fmt.Sprintf("v%05d", i), Groups: groups(r), Vector: clustered(r)}
	}
	return out
}

func clustered(r *rand.Rand) []float32 {
	center := rand.New(rand.NewPCG(3, uint64(r.IntN(200))))
	v := make([]float32, Dimensions)
	for i := range v {
		v[i] = float32(center.NormFloat64() + 0.5*r.NormFloat64())
	}
	return v
}

func vectorCases() []map[string]any {
	docs := VectorDocuments()
	r := rand.New(rand.NewPCG(4, 4))
	var out []map[string]any
	for _, f := range filters() {
		for range 6 {
			v := clustered(r)
			type near struct {
				key string
				far float64
			}
			var all []near
			for i := range docs {
				if lets(f, &docs[i]) {
					all = append(all, near{docs[i].Key, cosine(v, docs[i].Vector)})
				}
			}
			slices.SortFunc(all, func(a, b near) int { return cmp.Compare(a.far, b.far) })
			hits := []any{}
			for _, n := range all[:10] {
				hits = append(hits, map[string]any{"key": n.key, "distance": n.far})
			}
			values := make([]any, len(v))
			for i, x := range v {
				values[i] = x
			}
			out = append(out, map[string]any{"request": map[string]any{"index": Vectors, "vector": map[string]any{"model": VectorModel, "values": values}, "filter": f, "limit": 10}, "hits": hits})
		}
	}
	return out
}

func cosine(a, b []float32) float64 {
	dot, aa, bb := 0.0, 0.0, 0.0
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot, aa, bb = dot+x*y, aa+x*x, bb+y*y
	}
	return 1 - dot/math.Sqrt(aa*bb)
}
