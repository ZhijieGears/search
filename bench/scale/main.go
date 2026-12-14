// Command scale puts a million short documents into an index and takes how long searches are, under filters that let
// all of them through, one in 10 and one in 1000: go run ./scale load <note> [<documents>], then go run ./scale ask
// <note> [<operation>…] in bench/. The server is that of GEAR_TEST_DATABASE_URL (gearkit v0.7.0, dbtest); bench/results has how it
// was set up. The database stays until go run ./scale drop <note>.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database/dbtest"
	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/gen"
	"github.com/ZhijieGears/search/internal/lexdata"
)

const (
	index      = "scale"
	dimensions = 128
	clusters   = 1000
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) < 2 {
		return errors.New("scale load <note> [<documents>] | ask <note> [<operation>…] | drop <note>")
	}
	if args[0] == "load" {
		n := 1_000_000
		if len(args) > 2 {
			var err error
			if n, err = strconv.Atoi(args[2]); err != nil {
				return err
			}
		}
		return load(ctx, args[1], n)
	}
	b, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	var db dbtest.DB
	if err := json.Unmarshal(b, &db); err != nil {
		return err
	}
	if args[0] == "drop" {
		return drop(ctx, db)
	}
	g, err := open(db)
	if err != nil {
		return err
	}
	defer g.Close()
	return ask(ctx, g, args[2:])
}

func drop(ctx context.Context, db dbtest.DB) error {
	c, err := pgx.ParseConfig(db.OwnerURL)
	if err != nil {
		return err
	}
	name := c.Database
	c.Database = "postgres"
	conn, err := pgx.ConnectConfig(ctx, c)
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "DROP DATABASE "+pgx.Identifier{name}.Sanitize())
	return errors.Join(err, conn.Close(ctx))
}

func open(db dbtest.DB) (*search.Gear, error) {
	c, err := lexdata.Config(gearkit.LoadModes()["lazy"])
	if err != nil {
		return nil, err
	}
	c.Database = db.URL
	g, _, err := search.New("", c)
	return g, err
}

// word writes a number as a word of 2 letters a digit, the frequent ones short.
func word(n uint64) string {
	var b strings.Builder
	for {
		b.WriteByte("bcdfghklmnprstvz"[n%16])
		b.WriteByte("aeiou"[n/16%5])
		if n /= 80; n == 0 {
			return b.String() + "k"
		}
	}
}

type source struct {
	r *rand.Rand
	z *rand.Zipf
}

func from(seed uint64) *source {
	r := rand.New(rand.NewPCG(seed, 5))
	// Words are about as frequent as in a language (https://en.wikipedia.org/wiki/Zipf%27s_law).
	return &source{r, rand.NewZipf(r, 1.1, 8, 400_000)}
}

func (s *source) words(n int) string {
	out := make([]string, n)
	for i := range out {
		out[i] = word(s.z.Uint64())
	}
	return strings.Join(out, " ")
}

func (s *source) vector() []float32 {
	center := rand.New(rand.NewPCG(3, uint64(s.r.IntN(clusters))))
	v := make([]float32, dimensions)
	for i := range v {
		v[i] = float32(center.NormFloat64() + 0.5*s.r.NormFloat64())
	}
	return v
}

func (s *source) document(i int) gen.Document {
	groups := []string{}
	for _, n := range []int{10, 1000} {
		if s.r.IntN(n) == 0 {
			groups = append(groups, fmt.Sprintf("one in %d", n))
		}
	}
	d := gen.Document{
		Key: gen.Key(fmt.Sprintf("d%07d", i)), References: []gen.Reference{gen.Reference(fmt.Sprintf("file-%d", i/20))},
		Texts:      []gen.FieldText{{Field: "body", Text: s.words(30 + s.r.IntN(60))}},
		Attributes: []gen.Attribute{{Field: "group", Values: append(groups, fmt.Sprintf("unit %d", s.r.IntN(500)))}},
		Vector:     gen.NewOptVector(gen.Vector{Model: "m", Values: s.vector()}),
	}
	if i%5 == 0 {
		d.Completions = []gen.CompletionEntry{{Text: s.words(2 + s.r.IntN(2)), Weight: gen.NewOptInt(s.r.IntN(100_000))}}
	}
	return d
}

func load(ctx context.Context, note string, n int) error {
	db, _, err := dbtest.Create(ctx, "search", search.Migrations)
	if err != nil {
		return err
	}
	b, err := json.Marshal(db)
	if err != nil {
		return err
	}
	if err := os.WriteFile(note, b, 0o600); err != nil {
		return err
	}
	g, err := open(db)
	if err != nil {
		return err
	}
	defer g.Close()
	_, err = g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: index, Settings: gen.Settings{
		Languages: []gen.Language{"en"}, TextFields: []gen.Name{"body"}, FilterFields: []gen.FilterField{{Name: "group", Type: gen.FilterFieldTypeKeyword, Facet: gen.NewOptBool(true)}},
		Vector: gen.NewOptVectorSettings(gen.VectorSettings{Model: "m", Dimensions: dimensions, Distance: gen.VectorSettingsDistanceCosine}),
	}})
	if err != nil {
		return err
	}
	var next, done atomic.Int64
	var wg sync.WaitGroup
	errs := make([]error, 4)
	start := time.Now()
	for w := range errs {
		wg.Go(func() {
			for {
				batch := int(next.Add(1) - 1)
				if batch*1000 >= n {
					return
				}
				s := from(uint64(batch) + 100)
				req := &gen.PutDocumentsRequest{Index: index}
				for i := range 1000 {
					req.Documents = append(req.Documents, s.document(batch*1000+i))
				}
				if _, errs[w] = g.PutDocuments(ctx, req); errs[w] != nil {
					return
				}
				if d := done.Add(1000); d%50_000 == 0 {
					fmt.Printf("%d documents after %.0f s\n", d, time.Since(start).Seconds())
				}
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, db.OwnerURL)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, "VACUUM ANALYZE"); err != nil {
		return err
	}
	rows, err := conn.Query(ctx, "SELECT relname || ' ' || pg_size_pretty(pg_table_size(oid)) FROM pg_class WHERE relnamespace = 'gear_search'::regnamespace AND relkind IN ('r', 'i') AND relpages > 100 ORDER BY pg_table_size(oid) DESC")
	if err != nil {
		return err
	}
	sizes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	fmt.Println(strings.Join(sizes, "\n"))
	return err
}

func everyone() gen.Filter { return gen.Filter{All: []gen.Filter{}} }

func only(value string) gen.Filter {
	return gen.Filter{Field: gen.NewOptName("group"), In: []string{value}}
}

func ask(ctx context.Context, g *search.Gear, names []string) error {
	for _, op := range []struct {
		name string
		f    func(s *source, f gen.Filter) (int, error)
	}{
		{"searchText", func(s *source, f gen.Filter) (int, error) {
			r, err := g.SearchText(ctx, &gen.SearchTextRequest{Index: index, Query: gen.TextQuery{Text: s.words(2 + s.r.IntN(6))}, Filter: f, Facets: []gen.FacetRequest{{Field: "group"}}})
			if err != nil {
				return 0, err
			}
			return int(r.Total), nil
		}},
		{"searchVectors", func(s *source, f gen.Filter) (int, error) {
			r, err := g.SearchVectors(ctx, &gen.SearchVectorsRequest{Index: index, Vector: gen.Vector{Model: "m", Values: s.vector()}, Filter: f})
			if err != nil {
				return 0, err
			}
			return len(r.Hits), nil
		}},
		{"searchHybrid", func(s *source, f gen.Filter) (int, error) {
			r, err := g.SearchHybrid(ctx, &gen.SearchHybridRequest{Index: index, Query: gen.TextQuery{Text: s.words(2 + s.r.IntN(6))}, Vector: gen.Vector{Model: "m", Values: s.vector()}, Filter: f})
			if err != nil {
				return 0, err
			}
			return len(r.Hits), nil
		}},
		{"complete, 1 letter", completer(ctx, g, 1)},
		{"complete, 3 letters", completer(ctx, g, 3)},
		{"complete, 6 letters", completer(ctx, g, 6)},
	} {
		if len(names) > 0 && !slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(op.name, n) }) {
			continue
		}
		for _, f := range []struct {
			name   string
			filter gen.Filter
		}{{"all", everyone()}, {"1 in 10", only("one in 10")}, {"1 in 1000", only("one in 1000")}} {
			s := from(1)
			took := make([]time.Duration, 0, 40)
			found := 0
			for i := range 45 {
				start := time.Now()
				n, err := op.f(s, f.filter)
				if err != nil {
					return fmt.Errorf("%s, %s: %w", op.name, f.name, err)
				}
				// The first ones bring pages into memory.
				if i >= 5 {
					took = append(took, time.Since(start))
					found += n
				}
			}
			slices.Sort(took)
			fmt.Printf("%-20s %-10s median %7.1f ms, 95%% %7.1f ms, found %d on average\n", op.name, f.name, took[20].Seconds()*1000, took[38].Seconds()*1000, found/40)
		}
	}
	return nil
}

func completer(ctx context.Context, g *search.Gear, letters int) func(s *source, f gen.Filter) (int, error) {
	return func(s *source, f gen.Filter) (int, error) {
		typed := s.words(3)
		r, err := g.Complete(ctx, &gen.CompleteRequest{Index: index, Text: strings.ReplaceAll(typed, " ", "")[:letters], Filter: f})
		if err != nil {
			return 0, err
		}
		return len(r.Completions), nil
	}
}
