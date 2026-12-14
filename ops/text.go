package ops

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

// BM25 as Robertson and Zaragoza give it (2009, https://doi.org/10.1561/1500000019, equation 3.15) with the inverse
// document frequency of Lucene 10.3.2, which stays above zero; several fields are joined before saturation
// (BM25F, section 3.6 there).
const (
	k1 = 1.2
	b  = 0.75
)

// textQuery is the common part of the statements a text search is made of. The table expression r holds the
// documents found with their scores.
type textQuery struct {
	*query
	g      *generation
	parsed *parsed
	fields []int
	with   []string
}

func (s *Store) textQuery(ctx context.Context, tx pgx.Tx, g *generation, t *gen.TextQuery, f *gen.Filter) (*textQuery, error) {
	q := &textQuery{query: &query{}, g: g}
	where, err := q.where(f, &g.settings)
	if err != nil {
		return nil, err
	}
	a := g.analyzer(s.lexical)
	if q.parsed, err = a.parse(ctx, t); err != nil {
		return nil, err
	}
	weights := make([]float64, len(g.settings.TextFields))
	if t.Fields == nil {
		for i := range weights {
			q.fields = append(q.fields, i)
			weights[i] = 1
		}
	}
	for _, w := range t.Fields {
		i, ok := textField(&g.settings, w.Field)
		if !ok {
			return nil, invalid("the index has no text field %s", w.Field)
		}
		if slices.Contains(q.fields, i) {
			return nil, invalid("the text field %s comes twice", w.Field)
		}
		q.fields = append(q.fields, i)
		weights[i] = w.Weight.Or(1)
	}
	if err := q.settle(ctx, tx, f); err != nil {
		return nil, err
	}
	q.build(where, weights)
	return q, nil
}

// settle decides for each word that has other terms whether they count: only when no document let through has the
// word itself, and then those that one has.
func (q *textQuery) settle(ctx context.Context, tx pgx.Tx, f *gen.Filter) error {
	var ask lookups
	var others []string
	for i, w := range q.parsed.words {
		if len(w.others) == 0 {
			continue
		}
		ask.ask(i, oneOf(w.terms, w.prefixes, q.fields), 0)
		others = append(others, "")
		for _, t := range w.others {
			ask.ask(i, oneOf([]string{t}, nil, q.fields), 0)
			others = append(others, t)
		}
	}
	if others == nil {
		return nil
	}
	p := &query{}
	where, err := p.where(f, &q.g.settings)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT x.w, x.other FROM unnest(%s::int[], %s::text[], %s::text[]) WITH ORDINALITY x (w, q, other, n)
		WHERE EXISTS (SELECT FROM doc_%d d WHERE d.words @@ x.q::tsquery AND %s) ORDER BY x.n`, p.arg(ask.w), p.arg(ask.q), p.arg(others), q.g.id, where), p.args...)
	if err != nil {
		return err
	}
	var i int32
	var other string
	_, err = pgx.ForEachRow(rows, []any{&i, &other}, func() error {
		w := &q.parsed.words[i]
		switch {
		case other == "":
			w.others = nil
		case w.others != nil:
			w.instead = append(w.instead, other)
		}
		return nil
	})
	return err
}

func (q *textQuery) cte(name, format string, args ...any) {
	q.with = append(q.with, name+" AS MATERIALIZED ("+fmt.Sprintf(format, args...)+")")
}

func (q *textQuery) build(where string, weights []float64) {
	id := q.g.id
	lens := make([]string, len(q.fields))
	for i, f := range q.fields {
		lens[i] = fmt.Sprintf("d.lens[%d] * %s::float8", f+1, q.arg(weights[f]))
	}
	q.cte("v", "SELECT d.id, %s AS len FROM doc_%d d WHERE %s", strings.Join(lens, " + "), id, where)
	q.cte("s", "SELECT count(*)::float8 AS n, avg(len) AS len FROM v WHERE len > 0")

	var asked lookups
	var any []string
	required := 0
	for i, w := range q.parsed.words {
		if w.required {
			required++
		}
		if len(w.instead) > 0 {
			w.terms, w.prefixes = w.instead, nil
		}
		if len(w.prefixes)+len(w.instead) > 0 {
			asked.any(i, w.terms, w.prefixes, q.fields, weights)
		} else {
			asked.count(i, w.terms, q.fields, weights, "")
		}
		any = append(any, oneOf(w.terms, w.prefixes, q.fields))
	}
	// Each question is put by itself, OFFSET 0 sees to that, and only then are the documents let through taken from
	// the answers: what the planner knows of the column says nothing about one word. v decides who is seen.
	found := func(l *lookups) string {
		return fmt.Sprintf(`SELECT x.w, p.id AS doc, x.add FROM unnest(%s::int[], %s::text[], %s::float8[]) x (w, q, add)
			CROSS JOIN LATERAL (SELECT d.id FROM doc_%d d WHERE d.words @@ x.q::tsquery OFFSET 0) p`, q.arg(l.w), q.arg(l.q), q.arg(l.add), id)
	}
	q.cte("t", "%s", found(&asked))
	q.cte("m", "SELECT t.w, t.doc, v.len, sum(t.add) AS tf FROM t JOIN v ON v.id = t.doc GROUP BY 1, 2, 3")
	q.cte("i", "SELECT m.w, %s AS idf FROM m, s GROUP BY m.w, s.n", inverse("s.n", "count(*)"))

	var narrow []string
	for k, p := range q.parsed.phrases {
		name := fmt.Sprintf("p%d", k)
		q.phrase(name, p)
		narrow = append(narrow, "m.doc IN (SELECT doc FROM "+name+")")
	}
	for k, p := range q.parsed.exclude {
		name := fmt.Sprintf("x%d", k)
		q.phrase(name, p)
		narrow = append(narrow, "m.doc NOT IN (SELECT doc FROM "+name+")")
	}
	if narrow == nil {
		narrow = []string{"true"}
	}
	having := ""
	if required > 0 {
		list := make([]int32, 0, required)
		for i, w := range q.parsed.words {
			if w.required {
				list = append(list, int32(i))
			}
		}
		having = fmt.Sprintf(" HAVING count(*) FILTER (WHERE m.w = ANY(%s::int[])) = %d", q.arg(list), required)
	}
	points := "SELECT m.doc, m.w, i.idf * " + saturated("m") + " AS score FROM m JOIN i USING (w) CROSS JOIN s"
	if len(q.parsed.characters) > 0 {
		var single lookups
		for i, c := range q.parsed.characters {
			single.count(i, c, q.fields, weights, " & ("+strings.Join(any, " | ")+")")
		}
		q.cte("u", "%s", found(&single))
		q.cte("f", "SELECT doc, len FROM m GROUP BY 1, 2")
		q.cte("c", "SELECT u.w, u.doc, f.len, sum(u.add) AS tf FROM u JOIN f ON f.doc = u.doc GROUP BY 1, 2, 3")
		q.cte("e", "SELECT w, %s AS idf FROM c GROUP BY w", inverse("(SELECT count(*)::float8 FROM f)", "count(*)"))
		points += " UNION ALL SELECT c.doc, NULL, e.idf * " + saturated("c") + " FROM c JOIN e USING (w) CROSS JOIN s"
	}
	// The order of the sum is free, and with it the last bits of the score; documents that are alike must not be told
	// apart by them.
	q.cte("r", "SELECT m.doc, floor(sum(m.score) * 1e6 + 0.5) / 1e6 AS score FROM (%s) m WHERE %s GROUP BY m.doc%s", points, strings.Join(narrow, " AND "), having)
}

func inverse(all, with string) string {
	return fmt.Sprintf("ln(1 + (%s - %s + 0.5) / (%s + 0.5))", all, with, with)
}

func saturated(of string) string {
	return fmt.Sprintf("%v * %s.tf / (%s.tf + %v * (%v + %v * %s.len / s.len))", k1+1, of, of, k1, 1-b, b, of)
}

// phrase finds the documents that have every term of one of its ways, and looks the run of them up in their text.
func (q *textQuery) phrase(name string, p phrase) {
	parts := make([]string, len(p.ways))
	for i, way := range p.ways {
		run := inOrder(way)
		if p.open {
			run = strings.TrimSuffix(run, " ")
		}
		hits := make([]string, len(q.fields))
		for k, f := range q.fields {
			every := make([]string, len(way))
			for n, t := range way {
				every[n] = quoted(lexeme(f, t, 0))
			}
			hits[k] = fmt.Sprintf("(d.words @@ %s::text::tsquery AND strpos(b.terms[%d], %s) > 0)", q.arg(strings.Join(every, " & ")), f+1, q.arg(run))
		}
		parts[i] = fmt.Sprintf("SELECT d.id AS doc FROM doc_%d d JOIN body_%d b ON b.doc = d.id WHERE %s", q.g.id, q.g.id, strings.Join(hits, " OR "))
	}
	q.cte(name, "%s", strings.Join(parts, " UNION ALL "))
}

type textHit struct {
	doc   int64
	key   gen.Key
	score float64
}

type textResult struct {
	total  int64
	hits   []textHit
	facets []gen.Facet
}

func (q *textQuery) run(ctx context.Context, tx pgx.Tx, offset, limit int, facets []gen.FacetRequest) (*textResult, error) {
	out := &textResult{facets: make([]gen.Facet, len(facets))}
	for i, f := range facets {
		out.facets[i] = gen.Facet{Field: f.Field, Values: []gen.FacetValue{}}
	}
	if len(q.parsed.words) == 0 {
		return out, nil
	}
	parts := []string{
		"SELECT -1, count(*)::bigint, ''::text COLLATE \"C\", 0::float8 FROM r",
	}
	if limit > 0 {
		parts = append(parts, fmt.Sprintf(`(SELECT 0, d.id, d.key, t.score FROM (SELECT * FROM r ORDER BY score DESC FETCH FIRST (%s) ROWS WITH TIES) t
			JOIN doc_%d d ON d.id = t.doc ORDER BY t.score DESC, d.key OFFSET %s LIMIT %s)`, q.arg(offset+limit)+"::bigint", q.g.id, q.arg(offset), q.arg(limit)))
	}
	for k, f := range facets {
		i, field := filterField(&q.g.settings, f.Field)
		if field == nil || !field.Facet.Value {
			return nil, invalid("the index has no facet %s", f.Field)
		}
		start := tag(i, "")
		parts = append(parts, fmt.Sprintf(`(SELECT %d, count(*), substr(t, %d) COLLATE "C", 0 FROM r JOIN doc_%d d ON d.id = r.doc CROSS JOIN LATERAL unnest(d.tags) t
			WHERE starts_with(t, %s) GROUP BY t ORDER BY 2 DESC, 3 LIMIT %s)`, k+1, len(start)+1, q.g.id, q.arg(start), q.arg(f.Limit.Or(10))))
	}
	rows, err := tx.Query(ctx, "WITH "+strings.Join(q.with, ",\n")+"\n"+strings.Join(parts, "\nUNION ALL\n"), q.args...)
	if err != nil {
		return nil, err
	}
	var part int
	var n int64
	var text string
	var score float64
	_, err = pgx.ForEachRow(rows, []any{&part, &n, &text, &score}, func() error {
		switch part {
		case -1:
			out.total = n
		case 0:
			out.hits = append(out.hits, textHit{n, gen.Key(text), score})
		default:
			f := &out.facets[part-1]
			f.Values = append(f.Values, gen.FacetValue{Value: text, Count: n})
		}
		return nil
	})
	// UNION ALL promises no order.
	slices.SortFunc(out.hits, func(a, b textHit) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key)) })
	for _, f := range out.facets {
		slices.SortFunc(f.Values, func(a, b gen.FacetValue) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Value, b.Value))
		})
	}
	return out, err
}

func (s *Store) SearchText(ctx context.Context, req *gen.SearchTextRequest) (*gen.TextHits, error) {
	out := &gen.TextHits{}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		q, err := s.textQuery(ctx, tx, g, &req.Query, &req.Filter)
		if err != nil {
			return err
		}
		r, err := q.run(ctx, tx, req.Offset.Value, req.Limit.Or(10), req.Facets)
		if err != nil {
			return err
		}
		out.Total, out.Facets, out.Hits = r.total, r.facets, make([]gen.TextHit, len(r.hits))
		ids := make([]int64, len(r.hits))
		for i, h := range r.hits {
			out.Hits[i] = gen.TextHit{Key: h.key, Score: h.score}
			ids[i] = h.doc
		}
		marks, err := s.marker(g, q, req.Highlight)
		if err != nil {
			return err
		}
		docs, err := g.contents(ctx, tx, ids, req.Include, marks != nil)
		if err != nil {
			return err
		}
		for i, id := range ids {
			h := &out.Hits[i]
			if err := marks.mark(ctx, docs[id], &h.Highlights); err != nil {
				return err
			}
			include(docs[id], req.Include, &h.Content)
		}
		return nil
	})
	return out, err
}

func (g *generation) contents(ctx context.Context, tx pgx.Tx, ids []int64, include []gen.Include, marks bool) (map[int64]*gen.Document, error) {
	out := map[int64]*gen.Document{}
	if len(ids) == 0 || (len(include) == 0 && !marks) {
		return out, nil
	}
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT doc, source FROM body_%d WHERE doc = ANY($1)", g.id), ids)
	if err != nil {
		return nil, err
	}
	var id int64
	var source []byte
	_, err = pgx.ForEachRow(rows, []any{&id, &source}, func() error {
		out[id] = &gen.Document{}
		return out[id].UnmarshalJSON(source)
	})
	return out, err
}

func include(d *gen.Document, what []gen.Include, to *gen.OptContent) {
	if len(what) == 0 || d == nil {
		return
	}
	c := gen.Content{Language: d.Language}
	for _, w := range what {
		switch w {
		case gen.IncludeTexts:
			if c.Texts = d.Texts; c.Texts == nil {
				c.Texts = []gen.FieldText{}
			}
		case gen.IncludeAttributes:
			if c.Attributes = d.Attributes; c.Attributes == nil {
				c.Attributes = []gen.Attribute{}
			}
		case gen.IncludeReferences:
			if c.References = d.References; c.References == nil {
				c.References = []gen.Reference{}
			}
		}
	}
	to.SetTo(c)
}
