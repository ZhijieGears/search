package search

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

var ctx = context.Background()

func must[T any](t testing.TB) func(v T, err error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func testSettings() gen.Settings {
	return gen.Settings{
		Languages: []gen.Language{"en", "zh"}, TextFields: []gen.Name{"title", "body"},
		FilterFields: []gen.FilterField{
			{Name: "reader", Type: gen.FilterFieldTypeKeyword, Facet: gen.NewOptBool(true)}, {Name: "level", Type: gen.FilterFieldTypeNumber},
		},
		Vector: gen.NewOptVectorSettings(gen.VectorSettings{Model: "m", Dimensions: 16, Distance: gen.VectorSettingsDistanceCosine}),
	}
}

var vocabulary = strings.Fields("invoice contract payment supplier warehouse delivery 合同 付款 供应商 仓库 invoices paid late draft final 2026 crane excavator rental deposit")

func sentence(r *rand.Rand, n int) string {
	words := make([]string, n)
	for i := range words {
		words[i] = vocabulary[int(float64(len(vocabulary))*r.Float64()*r.Float64())]
	}
	return strings.Join(words, " ")
}

func direction(r *rand.Rand) []float32 {
	v := make([]float32, 16)
	for i := range v {
		v[i] = float32(r.NormFloat64())
	}
	return v
}

func randomDocument(r *rand.Rand, key string) gen.Document {
	d := gen.Document{Key: gen.Key(key), References: []gen.Reference{gen.Reference("file-" + key[:1])}, Texts: []gen.FieldText{{Field: "title", Text: sentence(r, 1+r.IntN(4))}, {Field: "body", Text: sentence(r, r.IntN(40))}}}
	readers := make([]string, 1+r.IntN(3))
	for i := range readers {
		readers[i] = fmt.Sprintf("r%d", r.IntN(12))
	}
	d.Attributes = []gen.Attribute{{Field: "reader", Values: readers}}
	if r.IntN(3) > 0 {
		d.Attributes = append(d.Attributes, gen.Attribute{Field: "level", Values: []string{fmt.Sprint(r.IntN(5))}})
	}
	if r.IntN(5) > 0 {
		d.Vector.SetTo(gen.Vector{Model: "m", Values: direction(r)})
	}
	d.Completions = []gen.CompletionEntry{{Text: sentence(r, 2), Weight: gen.NewOptInt(r.IntN(50))}}
	return d
}

func fill(t testing.TB, g *Gear, index gen.Name, docs []gen.Document) {
	t.Helper()
	must[*gen.Index](t)(g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: index, Settings: testSettings()}))
	for some := range slices.Chunk(docs, 200) {
		must[*gen.PutResult](t)(g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: index, Documents: some}))
	}
}

func randomFilter(r *rand.Rand, depth int) (gen.Filter, func(d *gen.Document) bool) {
	value := func(d *gen.Document, f gen.Name) []string {
		for _, a := range d.Attributes {
			if a.Field == f {
				return a.Values
			}
		}
		return nil
	}
	switch k := r.IntN(8); {
	case k < 3 && depth > 0:
		n := r.IntN(4)
		list := []gen.Filter{}
		var holds []func(d *gen.Document) bool
		for range n {
			f, h := randomFilter(r, depth-1)
			list, holds = append(list, f), append(holds, h)
		}
		if k == 0 {
			return gen.Filter{All: list}, func(d *gen.Document) bool {
				return !slices.ContainsFunc(holds, func(h func(*gen.Document) bool) bool { return !h(d) })
			}
		}
		return gen.Filter{Any: list}, func(d *gen.Document) bool {
			return slices.ContainsFunc(holds, func(h func(*gen.Document) bool) bool { return h(d) })
		}
	case k == 3 && depth > 0:
		f, h := randomFilter(r, depth-1)
		return gen.Filter{Not: &f}, func(d *gen.Document) bool { return !h(d) }
	case k == 4:
		at := r.IntN(5)
		return gen.Filter{Field: gen.NewOptName("level"), From: gen.NewOptString(fmt.Sprint(at))}, func(d *gen.Document) bool {
			v := value(d, "level")
			return v != nil && int(v[0][0]-'0') >= at
		}
	}
	in := make([]string, r.IntN(5))
	for i := range in {
		in[i] = fmt.Sprintf("r%d", r.IntN(14))
	}
	if r.IntN(4) == 0 {
		for i := range 200 {
			in = append(in, fmt.Sprintf("nobody%d", i))
		}
	}
	return gen.Filter{Field: gen.NewOptName("reader"), In: in}, func(d *gen.Document) bool {
		return slices.ContainsFunc(value(d, "reader"), func(v string) bool { return slices.Contains(in, v) })
	}
}

func asJSON(t testing.TB, v any) string {
	t.Helper()
	return string(must[[]byte](t)(json.Marshal(v)))
}

// answers asks everything that can be asked of an index under a filter.
func answers(t testing.TB, g *Gear, index gen.Name, f gen.Filter, seed uint64) []string {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	q := gen.TextQuery{Text: sentence(r, 1+r.IntN(3)), Prefix: gen.NewOptBool(r.IntN(2) == 0), Typos: gen.NewOptBool(r.IntN(2) == 0)}
	if r.IntN(3) == 0 {
		q.Text = strings.Replace(q.Text, "i", "o", 1)
	}
	if r.IntN(3) == 0 {
		q.Phrases = []string{sentence(r, 2)}
	}
	if r.IntN(3) == 0 {
		q.Exclude = []string{sentence(r, 1)}
	}
	v := gen.Vector{Model: "m", Values: direction(r)}
	facets := []gen.FacetRequest{{Field: "reader"}}
	highlight := gen.NewOptHighlight(gen.Highlight{})
	return []string{
		asJSON(t, must[*gen.TextHits](t)(g.SearchText(ctx, &gen.SearchTextRequest{Index: index, Query: q, Filter: f, Limit: gen.NewOptInt(50), Facets: facets, Highlight: highlight}))),
		asJSON(t, must[*gen.VectorHits](t)(g.SearchVectors(ctx, &gen.SearchVectorsRequest{Index: index, Vector: v, Filter: f, Limit: gen.NewOptInt(20)}))),
		asJSON(t, must[*gen.HybridHits](t)(g.SearchHybrid(ctx, &gen.SearchHybridRequest{Index: index, Query: q, Vector: v, Filter: f, Limit: gen.NewOptInt(20)}))),
		asJSON(t, must[*gen.Completions](t)(g.Complete(ctx, &gen.CompleteRequest{Index: index, Text: vocabulary[r.IntN(len(vocabulary))][:3], Filter: f}))),
	}
}

// Whatever a filter hides must not show anywhere in an answer: it has to be the answer of an index that never had
// the hidden documents.
func TestAFilterAnswersLikeAnIndexOfWhatItLetsThrough(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	r := rand.New(rand.NewPCG(1, 2))
	docs := make([]gen.Document, 300)
	for i := range docs {
		docs[i] = randomDocument(r, fmt.Sprintf("%03d", i))
	}
	fill(t, g, "whole", docs)
	for n := range 30 {
		f, holds := randomFilter(r, 3)
		seen := slices.DeleteFunc(slices.Clone(docs), func(d gen.Document) bool { return !holds(&d) })
		index := gen.Name(fmt.Sprintf("part-%d", n))
		fill(t, g, index, seen)
		everything := gen.Filter{All: []gen.Filter{}}
		for seed := range uint64(5) {
			got, want := answers(t, g, "whole", f, seed), answers(t, g, index, everything, seed)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("filter %s lets %d through:\n got  %v\n want %v", asJSON(t, f), len(seen), got, want)
			}
		}
	}
}

// same holds an index against one made anew from the documents it should have.
func same(t *testing.T, g *Gear, index gen.Name, docs map[string]gen.Document) {
	t.Helper()
	list := make([]gen.Document, 0, len(docs))
	for _, d := range docs {
		list = append(list, d)
	}
	fresh := index + "-fresh"
	fill(t, g, fresh, list)
	all := gen.Filter{All: []gen.Filter{}}
	for seed := range uint64(30) {
		if got, want := answers(t, g, index, all, seed), answers(t, g, fresh, all, seed); !reflect.DeepEqual(got, want) {
			t.Fatalf("after the writes:\n got  %v\n want %v", got, want)
		}
	}
	for _, i := range must[*gen.IndexList](t)(g.ListIndexes(ctx, &gen.ListIndexesRequest{Indexes: []gen.Name{index}})).Indexes {
		if int(i.Documents) != len(docs) {
			t.Errorf("%d documents, want %d", i.Documents, len(docs))
		}
	}
}

// Writers that share documents, and searches beside them; what is left is what the last write of each document said.
func TestConcurrentWritesAndSearches(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	fill(t, g, "busy", nil)
	var mu sync.Mutex
	var wg sync.WaitGroup
	want := map[string]gen.Document{}
	stop := make(chan struct{})
	for w := range 3 {
		wg.Go(func() {
			for n := uint64(0); ; n++ {
				select {
				case <-stop:
					return
				default:
					answers(t, g, "busy", gen.Filter{All: []gen.Filter{}}, n+uint64(w)*1000)
				}
			}
		})
	}
	var writers sync.WaitGroup
	for w := range 4 {
		writers.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 9))
			for range 15 {
				// The keys of the writers are their own, but for those beginning with s; all writers put the same there.
				var docs []gen.Document
				for _, k := range r.Perm(20)[:8] {
					docs = append(docs, randomDocument(r, fmt.Sprintf("%d-%02d", w, k)))
				}
				for _, k := range r.Perm(10)[:5] {
					docs = append(docs, randomDocument(rand.New(rand.NewPCG(uint64(k), 77)), fmt.Sprintf("s-%02d", k)))
				}
				if _, err := g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "busy", Documents: docs}); err != nil {
					t.Error(err)
					return
				}
				gone := gen.Key(fmt.Sprintf("%d-%02d", w, r.IntN(20)))
				if _, err := g.DeleteDocuments(ctx, &gen.DeleteDocumentsRequest{Index: "busy", Keys: []gen.Key{gone}}); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				for _, d := range docs {
					if o, ok := want[string(d.Key)]; ok && !d.Vector.Set && reflect.DeepEqual(o.Texts, d.Texts) {
						d.Vector = o.Vector
					}
					want[string(d.Key)] = d
				}
				delete(want, string(gone))
				mu.Unlock()
			}
		})
	}
	writers.Wait()
	close(stop)
	wg.Wait()
	same(t, g, "busy", want)
}

// An index is rebuilt and switched twice while documents are put, deleted and searched.
func TestRebuildWhileInUse(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	r := rand.New(rand.NewPCG(5, 6))
	want := map[string]gen.Document{}
	docs := make([]gen.Document, 400)
	for i := range docs {
		docs[i] = randomDocument(r, fmt.Sprintf("%03d", i))
		want[string(docs[i].Key)] = docs[i]
	}
	fill(t, g, "live", docs)
	var wg sync.WaitGroup
	var searches atomic.Int64
	stop := make(chan struct{})
	for range 3 {
		wg.Go(func() {
			for n := uint64(0); ; n++ {
				select {
				case <-stop:
					return
				default:
					answers(t, g, "live", gen.Filter{All: []gen.Filter{}}, n)
					searches.Add(1)
				}
			}
		})
	}
	wg.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			d := randomDocument(r, fmt.Sprintf("%03d", r.IntN(500)))
			if o, ok := want[string(d.Key)]; ok && !d.Vector.Set && reflect.DeepEqual(o.Texts, d.Texts) {
				d.Vector = o.Vector
			}
			gone := gen.Key(fmt.Sprintf("%03d", r.IntN(500)))
			if _, err := g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "live", Documents: []gen.Document{d}}); err != nil {
				t.Error(err)
				return
			}
			want[string(d.Key)] = d
			if _, err := g.DeleteDocuments(ctx, &gen.DeleteDocumentsRequest{Index: "live", Keys: []gen.Key{gone}}); err != nil {
				t.Error(err)
				return
			}
			delete(want, string(gone))
		}
	})
	for range 2 {
		must[*gen.Index](t)(g.StartRebuild(ctx, &gen.StartRebuildRequest{Index: "live"}))
		for {
			p := must[*gen.RebuildProgress](t)(g.AdvanceRebuild(ctx, &gen.AdvanceRebuildRequest{Index: "live", Documents: gen.NewOptInt(37)}))
			if p.Remaining == 0 {
				break
			}
		}
		must[*gen.Index](t)(g.SwitchIndex(ctx, &gen.SwitchIndexRequest{Index: "live"}))
	}
	close(stop)
	wg.Wait()
	if searches.Load() == 0 {
		t.Error("no search ran beside the rebuilds")
	}
	same(t, g, "live", want)
}

// tables gives every table of the Gear with all its rows as text.
func tables(t *testing.T, url string) map[string]string {
	t.Helper()
	conn := must[*pgx.Conn](t)(pgx.Connect(ctx, url))
	defer func() { _ = conn.Close(ctx) }()
	names := must[[]string](t)(pgx.CollectRows(must[pgx.Rows](t)(conn.Query(ctx, "SELECT tablename FROM pg_tables WHERE schemaname = 'gear_search'")), pgx.RowTo[string]))
	out := map[string]string{}
	for _, n := range names {
		var rows string
		if err := conn.QueryRow(ctx, "SELECT coalesce(string_agg(x::text, E'\n'), '') FROM "+pgx.Identifier{"gear_search", n}.Sanitize()+" x").Scan(&rows); err != nil {
			t.Fatal(err)
		}
		out[n] = rows
	}
	return out
}

func TestDeletingAPersonLeavesNothingBehind(t *testing.T) {
	c, db := configured(t, gearkit.Config{})
	g := gear(t, c)
	r := rand.New(rand.NewPCG(3, 3))
	docs := make([]gen.Document, 40)
	for i := range docs {
		docs[i] = randomDocument(r, fmt.Sprintf("%03d", i))
	}
	secret := func(key string, d gen.Document) gen.Document {
		d.Key, d.References = gen.Key(key), []gen.Reference{"person-zyxwina", "file-z"}
		d.Texts = []gen.FieldText{{Field: "title", Text: "Zyxwina Qotterham"}, {Field: "body", Text: "owes zyxwinas 4711"}}
		d.Attributes = []gen.Attribute{{Field: "reader", Values: []string{"zyxwina"}}}
		d.Completions = []gen.CompletionEntry{{Text: "Zyxwina Qotterham"}}
		return d
	}
	docs = append(docs, secret("zyxwina-1", docs[0]), secret("zyxwina-2", docs[1]))
	fill(t, g, "people", docs)
	// One that named the person and is put again without, one while a rebuild holds it twice.
	plain := docs[2]
	plain.Key = "zz"
	named := secret("zz", plain)
	must[*gen.PutResult](t)(g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "people", Documents: []gen.Document{named}}))
	must[*gen.PutResult](t)(g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "people", Documents: []gen.Document{plain}}))
	must[*gen.Index](t)(g.StartRebuild(ctx, &gen.StartRebuildRequest{Index: "people"}))
	must[*gen.RebuildProgress](t)(g.AdvanceRebuild(ctx, &gen.AdvanceRebuildRequest{Index: "people"}))
	d := must[*gen.Deleted](t)(g.DeleteDocuments(ctx, &gen.DeleteDocumentsRequest{Index: "people", References: []gen.Reference{"person-zyxwina"}}))
	if d.Deleted != 2 {
		t.Errorf("deleted %d documents, want 2", d.Deleted)
	}
	all := tables(t, db.OwnerURL)
	if len(all) != 12 {
		t.Errorf("%d tables, want the two of the indexes and five of each of the two generations", len(all))
	}
	for name, rows := range all {
		if low := strings.ToLower(rows); strings.Contains(low, "xwin") || strings.Contains(low, "qotter") {
			t.Errorf("%s still holds: %s", name, rows)
		}
		if strings.HasPrefix(name, "vector_") {
			n := 0
			for _, d := range append(docs[:40:40], plain) {
				if d.Vector.Set {
					n++
				}
			}
			if got := strings.Count(rows, "\n") + 1; got != n {
				t.Errorf("%s has %d vectors, want %d", name, got, n)
			}
		}
	}
	must[*gen.Dropped](t)(g.DropIndex(ctx, &gen.IndexRequest{Index: "people"}))
	for name, rows := range tables(t, db.OwnerURL) {
		if rows != "" || (name != "generation" && name != "search_index") {
			t.Errorf("after the index was dropped there is %s: %s", name, rows)
		}
	}
}

// The graph of an index answers nearly what comparing with every document does, with any share of the documents let
// through, and never fewer.
func TestApproximateSearchUnderFilters(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	g.store.ExactUpTo = 40
	r := rand.New(rand.NewPCG(11, 12))
	centers := make([][]float32, 20)
	for i := range centers {
		centers[i] = direction(r)
	}
	near := func() []float32 {
		v := direction(r)
		for i, x := range centers[r.IntN(len(centers))] {
			v[i] = v[i]*0.4 + x
		}
		return v
	}
	docs := make([]gen.Document, 5000)
	for i := range docs {
		docs[i] = gen.Document{Key: gen.Key(fmt.Sprintf("%04d", i)), Vector: gen.NewOptVector(gen.Vector{Model: "m", Values: near()})}
		for _, share := range []int{2, 10, 50, 100} {
			if r.IntN(share) == 0 {
				if docs[i].Attributes == nil {
					docs[i].Attributes = []gen.Attribute{{Field: "reader"}}
				}
				docs[i].Attributes[0].Values = append(docs[i].Attributes[0].Values, fmt.Sprintf("one in %d", share))
			}
		}
	}
	fill(t, g, "far", docs)
	for _, share := range []int{1, 2, 10, 50, 100} {
		f := gen.Filter{All: []gen.Filter{}}
		if share > 1 {
			f = gen.Filter{Field: gen.NewOptName("reader"), In: []string{fmt.Sprintf("one in %d", share)}}
		}
		hits, wanted, graph := 0, 0, 0
		for range 40 {
			req := &gen.SearchVectorsRequest{Index: "far", Vector: gen.Vector{Model: "m", Values: near()}, Filter: f, Limit: gen.NewOptInt(10)}
			got := must[*gen.VectorHits](t)(g.SearchVectors(ctx, req))
			req.Exact = gen.NewOptBool(true)
			want := must[*gen.VectorHits](t)(g.SearchVectors(ctx, req))
			if len(got.Hits) != 10 || len(want.Hits) != 10 || !want.Exact {
				t.Fatalf("one in %d: %d hits, and %d of the exact search", share, len(got.Hits), len(want.Hits))
			}
			if !got.Exact {
				graph++
			}
			for _, w := range want.Hits {
				wanted++
				if slices.ContainsFunc(got.Hits, func(h gen.VectorHit) bool { return h.Key == w.Key && math.Abs(h.Distance-w.Distance) < 1e-6 }) {
					hits++
				}
			}
		}
		recall := float64(hits) / float64(wanted)
		t.Logf("one in %d let through: recall %.3f, %d of 40 by the graph", share, recall, graph)
		if recall < 0.95 || graph == 0 {
			t.Errorf("one in %d let through: recall %.3f, %d of 40 by the graph", share, recall, graph)
		}
	}
}

func TestValuesAreNeverSQL(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	nasty := []string{"'; DROP TABLE generation; --", `"`, `\`, "{a,b}", "NULL", "$1", "%", "1:r", "a\tb\nc", "🙂 ＇"}
	docs := make([]gen.Document, len(nasty))
	for i, v := range nasty {
		docs[i] = gen.Document{
			Key: gen.Key(v), References: []gen.Reference{gen.Reference(v)}, Texts: []gen.FieldText{{Field: "title", Text: v + " common"}},
			Attributes: []gen.Attribute{{Field: "reader", Values: []string{v}}}, Completions: []gen.CompletionEntry{{Text: v + " common"}},
		}
	}
	fill(t, g, "odd", docs)
	for _, v := range nasty {
		f := gen.Filter{Field: gen.NewOptName("reader"), In: []string{v}}
		r := must[*gen.TextHits](t)(g.SearchText(ctx, &gen.SearchTextRequest{
			Index: "odd", Query: gen.TextQuery{Text: "common " + v}, Filter: f, Facets: []gen.FacetRequest{{Field: "reader"}}, Highlight: gen.NewOptHighlight(gen.Highlight{}),
		}))
		if len(r.Hits) != 1 || string(r.Hits[0].Key) != v || len(r.Facets[0].Values) != 1 || r.Facets[0].Values[0].Value != v {
			t.Errorf("%q: %s", v, asJSON(t, r))
		}
		if c := must[*gen.Completions](t)(g.Complete(ctx, &gen.CompleteRequest{Index: "odd", Text: "comm", Filter: f})); len(c.Completions) != 1 {
			t.Errorf("%q: %s", v, asJSON(t, c))
		}
		if d := must[*gen.Deleted](t)(g.DeleteDocuments(ctx, &gen.DeleteDocumentsRequest{Index: "odd", References: []gen.Reference{gen.Reference(v)}})); d.Deleted != 1 {
			t.Errorf("%q: deleted %d", v, d.Deleted)
		}
	}
}
