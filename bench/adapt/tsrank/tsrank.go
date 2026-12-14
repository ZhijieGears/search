// Package tsrank searches with what PostgreSQL 18.7 has itself: to_tsvector with positions and weights in a
// GIN index, tsquery, and ts_rank divided by 1 + the logarithm of the length.
package tsrank

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ZhijieGears/search/bench/adapt"
	"github.com/ZhijieGears/search/bench/adapt/store"
	"github.com/ZhijieGears/search/gen"
)

// The english configuration of PostgreSQL 18.7 leaves out stop words, which the cases look for, so this one has none.
const script = `
DO $$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_ts_config c JOIN pg_namespace n ON n.oid = c.cfgnamespace WHERE cfgname = 'words' AND nspname = 'bench_tsrank') THEN
    CREATE TEXT SEARCH DICTIONARY stems (TEMPLATE = snowball, Language = english);
    CREATE TEXT SEARCH CONFIGURATION words (COPY = simple);
    ALTER TEXT SEARCH CONFIGURATION words ALTER MAPPING FOR asciiword, word, hword_asciipart, hword_part, asciihword, hword WITH stems;
  END IF;
END $$;
CREATE FUNCTION field_%[1]d(source jsonb, name text) RETURNS text LANGUAGE sql AS $$ SELECT coalesce(string_agg(t->>'text', ''), '') FROM jsonb_array_elements(source->'texts') t WHERE t->>'field' = name $$;
CREATE TABLE ranked_%[1]d AS SELECT doc, setweight(to_tsvector('bench_tsrank.words', field_%[1]d(source, 'title')), 'A') || 'betweenfields:1'::tsvector
  || setweight(to_tsvector('bench_tsrank.words', field_%[1]d(source, 'body')), 'B') AS words FROM body_%[1]d;
ALTER TABLE ranked_%[1]d ADD PRIMARY KEY (doc);
CREATE INDEX ON ranked_%[1]d USING gin (words);
ANALYZE ranked_%[1]d`

type input struct {
	sql  string
	args []any
	// words are those of a query that is one of them, whose common ones do not find documents (searchText of
	// contract/openapi.yaml); counts gives for each how many documents have it, up to one more than is common.
	words  []string
	counts string
	seen   string
	filter []any
	facets []gen.FacetRequest
	none   bool
}

func Prepare(c map[string]any) any {
	r := &gen.SearchTextRequest{}
	adapt.Request(c, r)
	ctx := context.Background()
	s := store.Open()
	id, err := s.Tables(ctx, string(r.Index), "bench_tsrank", script)
	if err != nil {
		panic(err)
	}
	in := &input{facets: r.Facets}
	a := &adapt.Args{}
	within := ""
	weights := "{0,0,1,1}"
	if r.Query.Fields != nil {
		by := map[gen.Name]float64{}
		for _, f := range r.Query.Fields {
			by[f.Field] = f.Weight.Or(1)
		}
		weights = fmt.Sprintf("{0,0,%g,%g}", min(1, by["body"]/10), min(1, by["title"]/10))
		if by["title"] > 0 {
			within += "A"
		}
		if by["body"] > 0 {
			within += "B"
		}
	}
	lexemes := func(text string) []string {
		var out []string
		rows, err := s.Owner.Query(ctx, "SELECT DISTINCT unnest(lexemes) FROM ts_debug('bench_tsrank.words', $1) WHERE lexemes IS NOT NULL", text)
		if err == nil {
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			panic(err)
		}
		return out
	}
	quoted := func(l string) string { return "'" + strings.ReplaceAll(l, "'", "''") + "'" }
	label := func(q string) string {
		if within == "" {
			return q
		}
		return q + ":" + within
	}
	phrase := func(p string) string {
		var q string
		if err := s.Owner.QueryRow(ctx, "SELECT phraseto_tsquery('bench_tsrank.words', $1)::text", p).Scan(&q); err != nil {
			panic(err)
		}
		return "(" + q + ")"
	}
	var words []string
	for _, l := range lexemes(r.Query.Text) {
		words = append(words, label(quoted(l)))
	}
	if r.Query.Prefix.Value {
		typed := strings.Fields(r.Query.Text)
		last := typed[len(typed)-1]
		words = slices.DeleteFunc(words, func(w string) bool { return w == label(quoted(last)) })
		if within == "" {
			words = append(words, quoted(last)+":*")
		} else {
			words = append(words, quoted(last)+":*"+within)
		}
	}
	with := " | "
	if r.Query.Match.Value == gen.TextQueryMatchAll {
		with = " & "
	}
	var parts []string
	if len(words) > 0 {
		parts = append(parts, "("+strings.Join(words, with)+")")
	}
	for _, p := range r.Query.Phrases {
		if len(parts) > 0 {
			parts = parts[:0]
		}
		parts = append(parts, phrase(p))
	}
	for _, p := range r.Query.Exclude {
		parts = append(parts, "!"+phrase(p))
	}
	if len(words) == 0 && len(r.Query.Phrases) == 0 {
		in.none = true
		return in
	}
	q := a.Add(strings.Join(parts, " & ")) + "::text::tsquery"
	where := adapt.Where(a, &r.Filter)
	limit := r.Limit.Or(10)
	in.sql = fmt.Sprintf(`WITH r AS MATERIALIZED (SELECT d.id, d.key, ts_rank(%s::real[], w.words, %s, 1) AS score FROM bench_tsrank.ranked_%d w JOIN gear_search.doc_%d d ON d.id = w.doc
		WHERE w.words @@ %s AND %s) SELECT -1, '', count(*)::float8 FROM r`, a.Add(weights)+"::text", q, id, id, q, where)
	if limit > 0 {
		in.sql += fmt.Sprintf(" UNION ALL (SELECT 0, key, score FROM r ORDER BY score DESC, key OFFSET %d LIMIT %d)", r.Offset.Value, limit)
	}
	for i, f := range r.Facets {
		place := map[gen.Name]int{"shelf": 0, "group": 0}[f.Field]
		in.sql += fmt.Sprintf(` UNION ALL (SELECT %d, substr(t, 3), count(*) FROM r JOIN gear_search.doc_%d d USING (id) CROSS JOIN LATERAL unnest(d.tags) t WHERE starts_with(t, '%d:')
			GROUP BY t ORDER BY count(*) DESC, substr(t, 3) COLLATE "C" LIMIT %d)`, i+1, id, place, f.Limit.Or(10))
	}
	in.args = a.List
	if with == " | " && len(parts) == 1 && len(r.Query.Phrases) == 0 {
		c := &adapt.Args{}
		where := adapt.Where(c, &r.Filter)
		in.seen = fmt.Sprintf("SELECT count(*) FROM gear_search.doc_%d d WHERE d.lens[1] > 0 AND %s", id, where)
		in.words, in.filter = words, c.List
		in.counts = fmt.Sprintf("SELECT x.q, (SELECT count(*) FROM (SELECT FROM bench_tsrank.ranked_%d w JOIN gear_search.doc_%d d ON d.id = w.doc WHERE w.words @@ x.q::tsquery AND %s LIMIT $%d::bigint) y) FROM unnest($%d::text[]) x (q)",
			id, id, where, len(c.List)+1, len(c.List)+2)
	}
	return in
}

func (in *input) finders(ctx context.Context, db *pgxpool.Pool) (string, error) {
	var seen int
	if err := db.QueryRow(ctx, in.seen, in.filter...).Scan(&seen); err != nil {
		return "", err
	}
	most := max(seen/25, 1000)
	if seen <= most {
		return strings.Join(in.words, " | "), nil
	}
	rows, err := db.Query(ctx, in.counts, append(slices.Clone(in.filter), most+1, in.words)...)
	if err != nil {
		return "", err
	}
	var rare []string
	var word string
	var n int
	enough := false
	_, err = pgx.ForEachRow(rows, []any{&word, &n}, func() error {
		if n > 0 && n <= most {
			rare = append(rare, word)
			enough = enough || n >= 100
		}
		return nil
	})
	if !enough {
		rare = in.words
	}
	return strings.Join(rare, " | "), err
}

func Run(v any) any {
	in, _ := v.(*input)
	out := &gen.TextHits{Hits: []gen.TextHit{}, Facets: make([]gen.Facet, len(in.facets))}
	for i, f := range in.facets {
		out.Facets[i] = gen.Facet{Field: f.Field, Values: []gen.FacetValue{}}
	}
	if in.none {
		return out
	}
	ctx, db, args := context.Background(), store.Open().Owner, in.args
	if in.words != nil {
		q, err := in.finders(ctx, db)
		if err != nil {
			return err
		}
		args = append([]any{q}, args[1:]...)
	}
	rows, err := db.Query(ctx, in.sql, args...)
	if err != nil {
		return err
	}
	var part int
	var text string
	var number float64
	_, err = pgx.ForEachRow(rows, []any{&part, &text, &number}, func() error {
		switch part {
		case -1:
			out.Total = int64(number)
		case 0:
			out.Hits = append(out.Hits, gen.TextHit{Key: gen.Key(text), Score: number})
		default:
			f := &out.Facets[part-1]
			f.Values = append(f.Values, gen.FacetValue{Value: text, Count: int64(number)})
		}
		return nil
	})
	if err != nil {
		return err
	}
	return out
}
