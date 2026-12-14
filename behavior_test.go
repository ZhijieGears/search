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
		asJSON(t, must[*gen.Completions](t)(g.Complete(ctx, &gen.CompleteRequest{Index: index, Text: string([]rune(vocabulary[r.IntN(len(vocabulary))])[:1+r.IntN(2)]), Filter: f}))),
	}
}

// The Permissions paragraph of contract/openapi.yaml: an answer is the one an index holding only the documents the
// filter lets through would give.
func TestAFilterAnswersLikeAnIndexOfWhatItLetsThrough(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	g.store.CommonFrom = 15
	g.store.Walks = []int{6, 25}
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

// startRebuild of contract/openapi.yaml: searches go on on the old index, and writes go to both.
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
	if len(all) != 10 {
		t.Errorf("%d tables, want the two of the indexes and four of each of the two generations", len(all))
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

// searchVectors of contract/openapi.yaml: approximate, but never fewer hits than asked for.
func TestApproximateSearchUnderFilters(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	g.store.ExactUpTo = 40
	r := rand.New(rand.NewPCG(11, 12))
	centers := make([][]float32, 5)
	for i := range centers {
		centers[i] = direction(r)
	}
	area := 0
	near := func() []float32 {
		v := direction(r)
		area = r.IntN(len(centers))
		for i, x := range centers[area] {
			v[i] = v[i]*0.3 + x
		}
		return v
	}
	docs := make([]gen.Document, 5000)
	for i := range docs {
		docs[i] = gen.Document{Key: gen.Key(fmt.Sprintf("%04d", i)), Vector: gen.NewOptVector(gen.Vector{Model: "m", Values: near()})}
		values := []string{fmt.Sprintf("area %d", area)}
		for _, share := range []int{2, 10, 50, 100} {
			if r.IntN(share) == 0 {
				values = append(values, fmt.Sprintf("one in %d", share))
			}
		}
		docs[i].Attributes = []gen.Attribute{{Field: "reader", Values: values}}
	}
	fill(t, g, "far", docs)
	in := func(values ...string) gen.Filter { return gen.Filter{Field: gen.NewOptName("reader"), In: values} }
	one := func(share int) func() gen.Filter {
		return func() gen.Filter { return in(fmt.Sprintf("one in %d", share)) }
	}
	for _, c := range []struct {
		name   string
		filter func() gen.Filter
	}{
		{"all", func() gen.Filter { return gen.Filter{All: []gen.Filter{}} }},
		{"one in 2", one(2)},
		{"one in 10", one(10)},
		{"one in 50", one(50)},
		{"one in 100", one(100)},
		{"all but the area of the question", func() gen.Filter {
			hidden := in(fmt.Sprintf("area %d", area))
			return gen.Filter{Not: &hidden}
		}},
		{"one other area", func() gen.Filter { return in(fmt.Sprintf("area %d", (area+1)%len(centers))) }},
	} {
		hits, wanted, graph := 0, 0, 0
		for range 40 {
			q := near()
			req := &gen.SearchVectorsRequest{Index: "far", Vector: gen.Vector{Model: "m", Values: q}, Filter: c.filter(), Limit: gen.NewOptInt(10)}
			got := must[*gen.VectorHits](t)(g.SearchVectors(ctx, req))
			req.Exact = gen.NewOptBool(true)
			want := must[*gen.VectorHits](t)(g.SearchVectors(ctx, req))
			if len(got.Hits) != 10 || len(want.Hits) != 10 || !want.Exact {
				t.Fatalf("%s: %d hits, and %d of the exact search", c.name, len(got.Hits), len(want.Hits))
			}
			if !got.Exact {
				graph++
			}
			same := 0
			for _, w := range want.Hits {
				wanted++
				if slices.ContainsFunc(got.Hits, func(h gen.VectorHit) bool { return h.Key == w.Key && math.Abs(h.Distance-w.Distance) < 1e-6 }) {
					same++
				}
			}
			if hits += same; got.Exact && same < 10 {
				t.Errorf("%s: said to be exact, and %d of 10 are", c.name, same)
			}
		}
		recall := float64(hits) / float64(wanted)
		t.Logf("%s: recall %.3f, %d of 40 by the graph", c.name, recall, graph)
		if recall < 0.95 || (graph == 0 && strings.HasPrefix(c.name, "one in")) {
			t.Errorf("%s: recall %.3f, %d of 40 by the graph", c.name, recall, graph)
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

func TestProblemsSayWhatIsWrong(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	r := rand.New(rand.NewPCG(8, 8))
	docs := []gen.Document{randomDocument(r, "000"), randomDocument(r, "001")}
	docs[0].Vector.SetTo(gen.Vector{Model: "m", Values: direction(r)})
	fill(t, g, "one", docs)
	bare := testSettings()
	bare.Vector.Reset()
	must[*gen.Index](t)(g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: "bare", Settings: bare}))
	everything := gen.Filter{All: []gen.Filter{}}
	put := func(change func(d *gen.Document)) error {
		d := gen.Document{Key: "x"}
		change(&d)
		_, err := g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "one", Documents: []gen.Document{d}})
		return err
	}
	ask := func(change func(q *gen.SearchTextRequest)) error {
		q := &gen.SearchTextRequest{Index: "one", Query: gen.TextQuery{Text: "invoice"}, Filter: everything}
		change(q)
		_, err := g.SearchText(ctx, q)
		return err
	}
	near := func(index gen.Name, v gen.Vector) error {
		_, err := g.SearchVectors(ctx, &gen.SearchVectorsRequest{Index: index, Vector: v, Filter: everything})
		return err
	}
	filtered := func(f gen.Filter) error {
		return ask(func(q *gen.SearchTextRequest) { q.Filter = f })
	}
	field := func(name gen.Name) gen.Filter { return gen.Filter{Field: gen.NewOptName(name)} }
	with := func(f gen.Filter, change func(f *gen.Filter)) gen.Filter {
		change(&f)
		return f
	}
	deep := everything
	for range 20 {
		deep = gen.Filter{All: []gen.Filter{deep}}
	}
	many := make([]string, 30_000)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	half := with(field("reader"), func(f *gen.Filter) { f.In = many })
	second := func(_ any, err error) error { return err }
	wide := make([]string, 300_000)
	for i := range wide {
		wide[i] = string([]rune{rune(0x4E00 + r.IntN(20000)), rune(0x4E00 + r.IntN(20000))})
	}
	for _, p := range []struct {
		what, code string
		err        error
	}{
		{"an index that is not there", "search.index_not_found", near("none", gen.Vector{Model: "m", Values: direction(r)})},
		{"an index that has other settings", "search.index_exists", second(g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: "one", Settings: bare}))},
		{"a query vector of another model", "search.model_mismatch", near("one", gen.Vector{Model: "other", Values: direction(r)})},
		{"a document vector of another model", "search.model_mismatch", put(func(d *gen.Document) { d.Vector.SetTo(gen.Vector{Model: "other", Values: direction(r)}) })},
		{"a vector for an index without", "search.no_vectors", near("bare", gen.Vector{Model: "m", Values: direction(r)})},
		{"advancing no rebuild", "search.no_rebuild", second(g.AdvanceRebuild(ctx, &gen.AdvanceRebuildRequest{Index: "one"}))},
		{"switching to no rebuild", "search.no_rebuild", second(g.SwitchIndex(ctx, &gen.SwitchIndexRequest{Index: "one"}))},
		{"cancelling no rebuild", "search.no_rebuild", second(g.CancelRebuild(ctx, &gen.IndexRequest{Index: "one"}))},
		{"listing no rebuild", "search.no_rebuild", second(g.ListDocuments(ctx, &gen.ListDocumentsRequest{Index: "one", Rebuild: gen.NewOptBool(true)}))},

		{"a key twice", gearkit.CodeInvalidRequest, second(g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "one", Documents: []gen.Document{{Key: "x"}, {Key: "x"}}}))},
		{"a text field the index has not", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Texts = []gen.FieldText{{Field: "footer", Text: "a"}} })},
		{"a filter field the index has not", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Attributes = []gen.Attribute{{Field: "color", Values: []string{"a"}}} })},
		{"two numbers", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Attributes = []gen.Attribute{{Field: "level", Values: []string{"1", "2"}}} })},
		{"no number", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Attributes = []gen.Attribute{{Field: "level", Values: []string{"1e5"}}} })},
		{"U+0000", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Texts = []gen.FieldText{{Field: "body", Text: "a\x00b"}} })},
		{"too many dimensions", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Vector.SetTo(gen.Vector{Model: "m", Values: make([]float32, 17)}) })},
		{"no direction", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Vector.SetTo(gen.Vector{Model: "m", Values: make([]float32, 16)}) })},
		{"beyond binary16", gearkit.CodeInvalidRequest, near("one", gen.Vector{Model: "m", Values: append([]float32{70_000}, make([]float32, 15)...)})},
		{"too many different words", gearkit.CodeInvalidRequest, put(func(d *gen.Document) { d.Texts = []gen.FieldText{{Field: "body", Text: strings.Join(wide, " ")}} })},

		{"an empty condition", gearkit.CodeInvalidRequest, filtered(gen.Filter{})},
		{"two conditions in one", gearkit.CodeInvalidRequest, filtered(gen.Filter{All: []gen.Filter{}, Any: []gen.Filter{}})},
		{"a field without a condition", gearkit.CodeInvalidRequest, filtered(field("reader"))},
		{"a field the index has not", gearkit.CodeInvalidRequest, filtered(with(field("color"), func(f *gen.Filter) { f.In = []string{"a"} }))},
		{"values without a field", gearkit.CodeInvalidRequest, filtered(gen.Filter{All: []gen.Filter{}, In: []string{"a"}})},
		{"a range of keywords", gearkit.CodeInvalidRequest, filtered(with(field("reader"), func(f *gen.Filter) { f.From.SetTo("a") }))},
		{"a range to no number", gearkit.CodeInvalidRequest, filtered(with(field("level"), func(f *gen.Filter) { f.To.SetTo("high") }))},
		{"nested too deep", gearkit.CodeInvalidRequest, filtered(deep)},
		{"too many values together", gearkit.CodeInvalidRequest, filtered(gen.Filter{Any: []gen.Filter{half, half}})},

		{"a facet the index has not", gearkit.CodeInvalidRequest, ask(func(q *gen.SearchTextRequest) { q.Facets = []gen.FacetRequest{{Field: "level"}} })},
		{"searching a field the index has not", gearkit.CodeInvalidRequest, ask(func(q *gen.SearchTextRequest) { q.Query.Fields = []gen.FieldWeight{{Field: "footer"}} })},
		{"marking a field that is not searched", gearkit.CodeInvalidRequest, ask(func(q *gen.SearchTextRequest) {
			q.Query.Fields = []gen.FieldWeight{{Field: "title"}}
			q.Highlight.SetTo(gen.Highlight{Fields: []gen.Name{"body"}})
		})},
		{"a phrase without a word", gearkit.CodeInvalidRequest, ask(func(q *gen.SearchTextRequest) { q.Query.Phrases = []string{"?!"} })},
		{"what the contract forbids, called in the process", gearkit.CodeInvalidRequest, ask(func(q *gen.SearchTextRequest) { q.Limit.SetTo(1000) })},
	} {
		if p.err == nil {
			t.Errorf("%s: no error", p.what)
			continue
		}
		got := g.NewError(ctx, p.err).Response
		if got.Code != p.code || got.Retryable || got.Detail.Value == "" {
			t.Errorf("%s: %s, %v; %s", p.what, got.Code, got.Retryable, got.Detail.Value)
		}
	}
	must[*gen.Index](t)(g.StartRebuild(ctx, &gen.StartRebuildRequest{Index: "one", Settings: gen.NewOptSettings(func() gen.Settings {
		s := testSettings()
		s.Vector.Value.Model = "next"
		return s
	}())}))
	if _, err := g.StartRebuild(ctx, &gen.StartRebuildRequest{Index: "one"}); g.NewError(ctx, err).Response.Code != "search.rebuild_running" {
		t.Errorf("a second rebuild: %v", err)
	}
	for _, left := range []string{"documents are left", "no vector"} {
		_, err := g.SwitchIndex(ctx, &gen.SwitchIndexRequest{Index: "one"})
		if p := g.NewError(ctx, err).Response; p.Code != "search.rebuild_incomplete" || !strings.Contains(p.Detail.Value, left) {
			t.Errorf("switching too early: %v", err)
		}
		must[*gen.RebuildProgress](t)(g.AdvanceRebuild(ctx, &gen.AdvanceRebuildRequest{Index: "one"}))
	}
}

func TestExcerptsAreCutFromTheText(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	r := rand.New(rand.NewPCG(21, 4))
	docs := make([]gen.Document, 60)
	for i := range docs {
		docs[i] = gen.Document{Key: gen.Key(fmt.Sprintf("%03d", i)), Texts: []gen.FieldText{{Field: "title", Text: sentence(r, 3)}, {Field: "body", Text: sentence(r, 5+r.IntN(300)) + " naïve 🙂 Ｃｒａｎｅｓ"}}}
	}
	fill(t, g, "cut", docs)
	letter := func(c rune) bool { return c != ' ' && c < 0x2E80 }
	for _, query := range []string{"invoice payment", "供应商 crane", "naive", "contract"} {
		for _, length := range []int{20, 60, 200} {
			const most = 3
			hits := must[*gen.TextHits](t)(g.SearchText(ctx, &gen.SearchTextRequest{
				Index: "cut", Query: gen.TextQuery{Text: query}, Filter: gen.Filter{All: []gen.Filter{}}, Limit: gen.NewOptInt(60),
				Highlight: gen.NewOptHighlight(gen.Highlight{Length: gen.NewOptInt(length), Excerpts: gen.NewOptInt(most)}), Include: []gen.Include{gen.IncludeTexts},
			}))
			if len(hits.Hits) == 0 {
				t.Fatalf("%s: no hit", query)
			}
			for _, h := range hits.Hits {
				byField := map[gen.Name]int{}
				if len(h.Highlights) == 0 {
					t.Errorf("%s in %s: nothing marked", query, h.Key)
				}
				end := map[gen.Name]int{}
				for _, e := range h.Highlights {
					i := slices.IndexFunc(h.Content.Value.Texts, func(x gen.FieldText) bool { return x.Field == e.Field })
					whole, cut := []rune(h.Content.Value.Texts[i].Text), []rune(e.Text)
					stop := e.Start + len(cut)
					if stop > len(whole) || string(whole[e.Start:stop]) != e.Text || len(cut) > length {
						t.Fatalf("%s in %s: %q at %d is not a part of at most %d of %q", query, h.Key, e.Text, e.Start, length, string(whole))
					}
					if (e.Start > 0 && letter(whole[e.Start-1]) && letter(cut[0])) || (stop < len(whole) && letter(cut[len(cut)-1]) && letter(whole[stop])) {
						t.Errorf("%s in %s: %q cuts a word of %q", query, h.Key, e.Text, string(whole[max(0, e.Start-12):min(len(whole), stop+12)]))
					}
					last := e.Start - 1
					for _, m := range e.Matches {
						if m.Start <= last || m.End <= m.Start || m.End > stop {
							t.Errorf("%s in %s: match %v of %q", query, h.Key, m, e.Text)
						}
						last = m.End
					}
					if byField[e.Field]++; byField[e.Field] > most || e.Start < end[e.Field] || len(e.Matches) == 0 {
						t.Errorf("%s in %s: excerpt %d of %s at %d after one to %d, with %d matches", query, h.Key, byField[e.Field], e.Field, e.Start, end[e.Field], len(e.Matches))
					}
					end[e.Field] = stop
				}
			}
		}
	}
}

// Common words of contract/openapi.yaml: they find nothing beside a rarer word, and count in the first documents found with the
// statistics of those.
func TestCommonWordsOnlyAdd(t *testing.T) {
	c, _ := configured(t, gearkit.Config{})
	g := gear(t, c)
	g.store.CommonFrom = 3
	docs := make([]gen.Document, 10)
	for i := range docs {
		text := "the the house"
		switch i {
		case 0:
			text = "the crane stands"
		case 1:
			text = "crane stands here"
		}
		docs[i] = gen.Document{Key: gen.Key(fmt.Sprint(i)), Texts: []gen.FieldText{{Field: "body", Text: text}}}
	}
	fill(t, g, "common", docs)
	ask := func(q gen.TextQuery) *gen.TextHits {
		return must[*gen.TextHits](t)(g.SearchText(ctx, &gen.SearchTextRequest{Index: "common", Query: q, Filter: gen.Filter{All: []gen.Filter{}}}))
	}
	hits := ask(gen.TextQuery{Text: "the crane"})
	// Every document has 3 words, so the length changes nothing: a word that occurs once gives its idf (BM25 of
	// contract/openapi.yaml, 2.2 / (1 + 1.2)). crane is in 2 of 10 documents, the in 1 of the 2 found.
	idf := func(n, with float64) float64 { return math.Log(1 + (n-with+0.5)/(with+0.5)) }
	crane, the := idf(10, 2), idf(2, 1)
	if hits.Total != 2 || hits.Hits[0].Key != "0" || math.Abs(hits.Hits[0].Score-crane-the) > 1e-6 || math.Abs(hits.Hits[1].Score-crane) > 1e-6 {
		t.Errorf("%s, want %f and %f", asJSON(t, hits), crane+the, crane)
	}
	for _, q := range []struct {
		query gen.TextQuery
		total int64
	}{
		{gen.TextQuery{Text: "the"}, 9},
		{gen.TextQuery{Text: "the zebra"}, 9},
		{gen.TextQuery{Text: "the house"}, 9},
		{gen.TextQuery{Text: "the crane", Match: gen.NewOptTextQueryMatch(gen.TextQueryMatchAll)}, 1},
		{gen.TextQuery{Text: "crane", Phrases: []string{"the house"}}, 8},
		{gen.TextQuery{Text: "crane", Exclude: []string{"the"}}, 1},
	} {
		if got := ask(q.query); got.Total != q.total {
			t.Errorf("%s: %d documents, want %d", asJSON(t, q.query), got.Total, q.total)
		}
	}
}

// The first pgvector that is safe is 0.8.7 (https://api.osv.dev/v1/vulns/CVE-2026-103484).
func TestAnOldPgvectorIsRefused(t *testing.T) {
	for version, want := range map[string]bool{"0.8.7": true, "0.8.10": true, "0.9.0": true, "1.0.0": true, "1.0": true, "0.8.6": false, "0.8": false, "0.7.9": false, "": false, "one": false} {
		if atLeast(version, safeVector) != want {
			t.Errorf("%q: %v", version, !want)
		}
	}
	c, db := configured(t, gearkit.Config{})
	conn := must[*pgx.Conn](t)(pgx.Connect(ctx, db.OwnerURL))
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "UPDATE pg_extension SET extversion = '0.8.6' WHERE extname = 'vector'"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := New("", c); err == nil || !strings.Contains(err.Error(), "ALTER EXTENSION vector UPDATE") {
		t.Errorf("the Gear opens on pgvector 0.8.6: %v", err)
	}
}
