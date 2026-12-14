package compare

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"

	"github.com/ZhijieGears/search/internal/casejson"
)

// decoded brings an answer or an expectation to the same plain form.
func decoded(v any) map[string]any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out map[string]any
	if casejson.Decode(b, &out) != nil {
		return nil
	}
	return out
}

func keys(hits any) []string {
	list, _ := hits.([]any)
	out := make([]string, 0, len(list))
	for _, h := range list {
		m, _ := h.(map[string]any)
		k, _ := m["key"].(string)
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// checkText compares which documents were found and how often each value of a facet occurs. How well they are ranked
// is no matter of right or wrong: judged queries say that (README.md).
func checkText(got any, k map[string]any) bool {
	g, w := decoded(got), decoded(k)
	if g == nil || !casejson.Same(g["total"], w["total"]) || !casejson.Same(g["facets"], w["facets"]) {
		return false
	}
	want, ok := w["hits"]
	if !ok {
		return true
	}
	total, _ := w["total"].(json.Number).Int64()
	if a, b := keys(g["hits"]), keys(want); int(total) == len(b) {
		return reflect.DeepEqual(a, b)
	}
	return len(keys(g["hits"])) == len(keys(want))
}

// checkNearest wants as many documents as there are, at their true distance, and at least 9 of 10 of the nearest.
func checkNearest(got any, k map[string]any) bool {
	g, w := decoded(got), decoded(k)
	if g == nil {
		return false
	}
	found, _ := g["hits"].([]any)
	want, _ := w["hits"].([]any)
	if len(found) != len(want) {
		return false
	}
	far := func(list []any) map[string]float64 {
		out := map[string]float64{}
		for _, h := range list {
			m, _ := h.(map[string]any)
			key, _ := m["key"].(string)
			d, _ := m["distance"].(json.Number)
			out[key], _ = d.Float64()
		}
		return out
	}
	a, b := far(found), far(want)
	right := 0
	for key, d := range b {
		if x, ok := a[key]; ok {
			if math.Abs(x-d) > 1e-3*(1+math.Abs(d)) {
				return false
			}
			right++
		}
	}
	return 10*right >= 9*len(b)
}
