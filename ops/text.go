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
// documents found with their scores; used tells for which words only the others were found.
type textQuery struct {
	*query
	g      *generation
	parsed *parsed
	fields []int
	with   []string
}

func (s *Store) textQuery(ctx context.Context, g *generation, t *gen.TextQuery, f *gen.Filter) (*textQuery, error) {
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
	q.build(where, weights)
	return q, nil
}

func (q *textQuery) cte(name, format string, args ...any) {
	q.with = append(q.with, name+" AS MATERIALIZED ("+fmt.Sprintf(format, args...)+")")
}

func (q *textQuery) build(where string, weights []float64) {
	id := q.g.id
	fields := make([]int16, len(q.fields))
	lens := make([]string, len(q.fields))
	for i, f := range q.fields {
		fields[i] = int16(f + 1)
		lens[i] = fmt.Sprintf("d.lens[%d] * %s::float8", f+1, q.arg(weights[f]))
	}
	of, weight := q.arg(fields)+"::smallint[]", q.arg(weights)+"::float8[]"
	q.cte("v", "SELECT d.id, %s AS len FROM doc_%d d WHERE %s", strings.Join(lens, " + "), id, where)
	q.cte("s", "SELECT count(*)::float8 AS n, avg(len) AS len FROM v WHERE len > 0")

	var terms, froms, tos, others []string
	var termOf, rangeOf, otherOf []int32
	required := 0
	for i, w := range q.parsed.words {
		if w.required {
			required++
		}
		for _, t := range w.terms {
			if !slices.ContainsFunc(w.prefixes, func(p string) bool { return strings.HasPrefix(t, p) }) {
				terms, termOf = append(terms, t), append(termOf, int32(i))
			}
		}
		for k, p := range w.prefixes {
			if !slices.ContainsFunc(w.prefixes[:k], func(o string) bool { return strings.HasPrefix(p, o) }) {
				froms, tos, rangeOf = append(froms, p), append(tos, after(p)), append(rangeOf, int32(i))
			}
		}
		for _, t := range w.others {
			others, otherOf = append(others, t), append(otherOf, int32(i))
		}
	}
	const found = `SELECT x.w, p.doc, v.len, sum(p.tf * (%s)[p.field]) AS tf FROM %s JOIN posting_%d p ON %s JOIN v ON v.id = p.doc WHERE p.field = ANY(%s)%s GROUP BY 1, 2, 3`
	at := `p.term = x.term`
	parts := []string{fmt.Sprintf(found, weight, "unnest("+q.arg(termOf)+"::int[], "+q.arg(terms)+"::text[]) x (w, term)", id, at, of, "")}
	if len(froms) > 0 {
		parts = append(parts, fmt.Sprintf(found, weight, "unnest("+q.arg(rangeOf)+"::int[], "+q.arg(froms)+"::text[], "+q.arg(tos)+"::text[]) x (w, a, z)", id,
			"p.term >= x.a AND p.term < x.z", of, ""))
	}
	q.cte("m0", "SELECT w, doc, len, sum(tf) AS tf FROM (%s) y GROUP BY 1, 2, 3", strings.Join(parts, " UNION ALL "))
	m := "SELECT *, false AS other FROM m0"
	if len(others) > 0 {
		m += " UNION ALL " + fmt.Sprintf(strings.Replace(found, "AS tf FROM", "AS tf, true FROM", 1), weight, "unnest("+q.arg(otherOf)+"::int[], "+q.arg(others)+"::text[]) x (w, term)", id, at, of,
			" AND x.w NOT IN (SELECT w FROM m0)")
	}
	q.cte("m", "%s", m)
	q.cte("i", "SELECT m.w, bool_or(m.other) AS other, ln(1 + (s.n - count(*) + 0.5) / (count(*) + 0.5)) AS idf FROM m, s GROUP BY m.w, s.n")

	var narrow []string
	for k, p := range q.parsed.phrases {
		name := fmt.Sprintf("p%d", k)
		q.phrase(name, p, of)
		narrow = append(narrow, "m.doc IN (SELECT doc FROM "+name+")")
	}
	for k, p := range q.parsed.exclude {
		name := fmt.Sprintf("x%d", k)
		q.phrase(name, p, of)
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
	// The order of the sum is free, and with it the last bits of the score; documents that are alike must not be told
	// apart by them.
	q.cte("r", `SELECT m.doc, floor(sum(i.idf * m.tf * %v / (m.tf + %v * (%v + %v * m.len / s.len))) * 1e6 + 0.5) / 1e6 AS score
		FROM m JOIN i USING (w) CROSS JOIN s WHERE %s GROUP BY m.doc%s`, k1+1, k1, 1-b, b, strings.Join(narrow, " AND "), having)
}

// phrase finds the documents that have every term of one of its ways, and looks the run of them up in their text.
func (q *textQuery) phrase(name string, p phrase, of string) {
	parts := make([]string, len(p.ways))
	for i, way := range p.ways {
		run, whole := inOrder(way), way
		last := way[len(way)-1]
		if p.open {
			run, whole = strings.TrimSuffix(run, " "), way[:len(way)-1]
		}
		hits := make([]string, len(q.fields))
		for k, f := range q.fields {
			hits[k] = fmt.Sprintf("strpos(b.terms[%d], %s) > 0", f+1, q.arg(run))
		}
		distinct := slices.Compact(slices.Sorted(slices.Values(whole)))
		have := fmt.Sprintf("SELECT p.doc FROM posting_%d p WHERE p.field = ANY(%s) AND p.term = ANY(%s::text[]) GROUP BY p.doc HAVING count(DISTINCT p.term) = %d",
			q.g.id, of, q.arg(distinct), len(distinct))
		if len(whole) == 0 {
			have = fmt.Sprintf("SELECT p.doc FROM posting_%d p WHERE p.field = ANY(%s) AND p.term >= %s AND p.term < %s", q.g.id, of, q.arg(last), q.arg(after(last)))
		}
		parts[i] = fmt.Sprintf("SELECT b.doc FROM body_%d b WHERE b.doc IN (%s) AND (%s)", q.g.id, have, strings.Join(hits, " OR "))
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
	// others are the words that were found only through their other terms.
	others []int32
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
		"SELECT -2, count(*)::bigint, ''::text COLLATE \"C\", 0::float8 FROM r",
		"SELECT -1, w, '', 0 FROM i WHERE other",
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
		case -2:
			out.total = n
		case -1:
			out.others = append(out.others, int32(n))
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
		q, err := s.textQuery(ctx, g, &req.Query, &req.Filter)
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
		marks, err := s.marker(g, q, r, req.Highlight)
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
