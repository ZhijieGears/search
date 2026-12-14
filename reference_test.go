package search

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/ZhijieGears/search/internal/casejson"
)

type stored struct {
	Reference struct{ Name, Version, Runtime string } `json:"reference"`
	Entries   []map[string]any                        `json:"entries"`
}

// expected gives the case with that note, which the Gear and tests/cases/searchText.json agree on already.
func expected(t *testing.T, file string) (stored, map[string]map[string]any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("tests", "sources", file))
	if err != nil {
		t.Fatal(err)
	}
	var s stored
	if err := casejson.Decode(b, &s); err != nil {
		t.Fatal(err)
	}
	byNote := map[string]map[string]any{}
	for _, f := range []string{"searchText.json", "searchVectors.json"} {
		for _, c := range readCases(t, filepath.Join("tests", "cases", f)).Cases {
			n, _ := c["note"].(string)
			byNote[f+n] = c
		}
	}
	return s, byNote
}

func list(v any) []map[string]any {
	l, _ := v.([]any)
	out := make([]map[string]any, len(l))
	for i, x := range l {
		out[i], _ = x.(map[string]any)
	}
	return out
}

// PostgreSQL 18.7 finds the same documents and counts the same values; it ranks them in another way, so only the keys
// of pages that hold all are compared.
func TestPostgreSQLFindsTheSame(t *testing.T) {
	s, cases := expected(t, "postgresql-search-text.json")
	for _, e := range s.Entries {
		note, _ := e["note"].(string)
		c := cases["searchText.json"+note]
		if !casejson.Same(e["total"], c["total"]) || !casejson.Same(e["facets"], c["facets"]) {
			t.Errorf("%s: %v %v, want %v %v", note, e["total"], e["facets"], c["total"], c["facets"])
		}
		keys := []any{}
		for _, h := range list(c["hits"]) {
			keys = append(keys, h["key"])
		}
		slices.SortFunc(keys, func(a, b any) int {
			x, _ := a.(string)
			y, _ := b.(string)
			if x < y {
				return -1
			}
			return 1
		})
		n, _ := c["total"].(json.Number)
		if total, _ := n.Int64(); int(total) == len(keys) && !reflect.DeepEqual(e["keys"], any(keys)) {
			t.Errorf("%s: %v, want %v", note, e["keys"], keys)
		}
	}
	if len(s.Entries) < 30 {
		t.Errorf("%d entries", len(s.Entries))
	}
}

func TestPgvectorFindsTheSame(t *testing.T) {
	s, cases := expected(t, "pgvector-search-vectors.json")
	for _, e := range s.Entries {
		note, _ := e["note"].(string)
		got, want := list(e["hits"]), list(cases["searchVectors.json"+note]["hits"])
		if len(got) != len(want) {
			t.Errorf("%s: %d hits, want %d", note, len(got), len(want))
			continue
		}
		for i := range got {
			a, _ := got[i]["distance"].(json.Number)
			b, _ := want[i]["distance"].(json.Number)
			x, _ := a.Float64()
			y, _ := b.Float64()
			if got[i]["key"] != want[i]["key"] || math.Abs(x-y) > 1e-5*(1+math.Abs(y)) {
				t.Errorf("%s: hit %d is %v, want %v", note, i+1, got[i], want[i])
			}
		}
	}
	if len(s.Entries) < 15 {
		t.Errorf("%d entries", len(s.Entries))
	}
}
