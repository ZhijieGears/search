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

type textQuery struct {
	*query
	g       *generation
	parsed  *parsed
	fields  []int
	weights []float64
	with    []string
	n, mean float64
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
	q.weights = weights
	if err := q.settle(ctx, tx, f); err != nil {
		return nil, err
	}
	if err := q.measure(ctx, tx, f); err != nil {
		return nil, err
	}
	if err := q.sort(ctx, tx, f, s.CommonFrom); err != nil {
		return nil, err
	}
	q.build(where)
	return q, nil
}

func (q *textQuery) length(p *query) string {
	lens := make([]string, len(q.fields))
	for i, f := range q.fields {
		lens[i] = fmt.Sprintf("d.lens[%d] * %s::float8", f+1, p.arg(q.weights[f]))
	}
	return strings.Join(lens, " + ")
}

// measure counts the documents let through that have a word at all, and how long they are on average: what the scores
// of contract/openapi.yaml are relative to.
func (q *textQuery) measure(ctx context.Context, tx pgx.Tx, f *gen.Filter) error {
	p := &query{}
	where, err := p.where(f, &q.g.settings)
	if err != nil {
		return err
	}
	return tx.QueryRow(ctx, fmt.Sprintf("SELECT count(*)::float8, coalesce(avg(len), 1) FROM (SELECT %s AS len FROM doc_%d d WHERE %s) d WHERE len > 0", q.length(p), q.g.id, where), p.args...).Scan(&q.n, &q.mean)
}

// A word is common from one in 25 of the documents let through, a pair from one in 5, and never with fewer than 1000
// (searchText of contract/openapi.yaml). For German and English one in 25 ranked better than one in 5 and took half the
// time, for the pairs of Korean it ranked worse (bench/results/2026-12-14-relevance/common.txt).
const (
	commonWord = 25
	commonPair = 5
	commonFrom = 1000
)

// sort finds the common words: a question in a natural language has some that most documents have, and reading those for
// each of them takes longer than everything else (bench/results/2026-12-14-relevance/common.txt).
func (q *textQuery) sort(ctx context.Context, tx pgx.Tx, f *gen.Filter, from int) error {
	if int(q.n) <= from {
		return nil
	}
	p := &query{}
	where, err := p.where(f, &q.g.settings)
	if err != nil {
		return err
	}
	var ask lookups
	most := make([]int, len(q.parsed.words))
	for i := range q.parsed.words {
		w := &q.parsed.words[i]
		terms, prefixes := w.counted()
		ask.ask(i, oneOf(terms, prefixes, q.fields), 0)
		if most[i] = max(int(q.n)/commonWord, from); w.pair {
			most[i] = max(int(q.n)/commonPair, from)
		}
	}
	rows, err := tx.Query(ctx, fmt.Sprintf("SELECT x.w, (SELECT count(*) FROM (SELECT FROM doc_%d d WHERE d.words @@ x.q::tsquery AND %s LIMIT x.most + 1) y) FROM unnest(%s::int[], %s::text[], %s::int[]) x (w, q, most)",
		q.g.id, where, p.arg(ask.w), p.arg(ask.q), p.arg(most)), p.args...)
	if err != nil {
		return err
	}
	var common []int
	finds := 0
	var i, n int
	_, err = pgx.ForEachRow(rows, []any{&i, &n}, func() error {
		w := &q.parsed.words[i]
		if n > most[i] && !w.required && !w.inPhrase {
			common = append(common, i)
		} else {
			finds = max(finds, n)
		}
		return nil
	})
	// One word that fills the longest page, 100 hits, is enough to leave the common ones out (contract/openapi.yaml).
	if err != nil || finds < max(from/10, 1) {
		return err
	}
	for _, i := range common {
		q.parsed.words[i].common = true
	}
	return nil
}

// typos of contract/openapi.yaml: the other terms count only when no document let through has the word itself.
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
	var i int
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

func (q *textQuery) build(where string) {
	id := q.g.id
	length := q.length(q.query)
	n, mean := q.arg(q.n)+"::float8", q.arg(q.mean)+"::float8"

	var asked lookups
	required := 0
	for i, w := range q.parsed.words {
		if w.common {
			continue
		}
		if w.required {
			required++
		}
		terms, prefixes := w.counted()
		if len(prefixes)+len(w.instead) > 0 {
			asked.any(i, terms, prefixes, q.fields, q.weights)
		} else {
			asked.count(i, terms, q.fields, q.weights)
		}
	}
	// OFFSET 0 has PostgreSQL 18.7 plan one question as it is, whatever it expects of all of them together.
	found := func(l *lookups) string {
		return fmt.Sprintf(`SELECT x.w, p.id AS doc, p.len, x.add FROM unnest(%s::int[], %s::text[], %s::float8[]) x (w, q, add)
			CROSS JOIN LATERAL (SELECT d.id, %s AS len FROM doc_%d d WHERE d.words @@ x.q::tsquery AND %s OFFSET 0) p`, q.arg(l.w), q.arg(l.q), q.arg(l.add), length, id, where)
	}
	q.cte("t", "%s", found(&asked))
	q.cte("m", "SELECT w, doc, len, sum(add) AS tf FROM t GROUP BY 1, 2, 3")
	q.cte("i", "SELECT w, %s AS idf FROM m GROUP BY w", inverse(n, "count(*)"))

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
		list := make([]int, 0, required)
		for i, w := range q.parsed.words {
			if w.required {
				list = append(list, i)
			}
		}
		having = fmt.Sprintf(" HAVING count(*) FILTER (WHERE m.w = ANY(%s::int[])) = %d", q.arg(list), required)
	}
	// PostgreSQL 18 sums in any order (section 9.21), which changes the last bits; documents that are alike must not be told apart
	// by them.
	q.cte("r", "SELECT m.doc, m.len, "+rounded(fmt.Sprintf("sum(i.idf * %v * m.tf / (m.tf + %v * (%v + %v * m.len / %s)))", k1+1, k1, 1-b, b, mean))+` AS score
		FROM m JOIN i USING (w) WHERE %s GROUP BY m.doc, m.len%s`, strings.Join(narrow, " AND "), having)
}

func rounded(score string) string { return "floor(" + score + " * 1e6 + 0.5) / 1e6" }

func inverse(all, with string) string {
	return fmt.Sprintf("ln(1 + (%s - %s + 0.5) / (%s + 0.5))", all, with, with)
}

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
		parts[i] = fmt.Sprintf("SELECT b.doc FROM doc_%d d JOIN body_%d b ON b.doc = d.id WHERE %s", q.g.id, q.g.id, strings.Join(hits, " OR "))
	}
	q.cte(name, "%s", strings.Join(parts, " UNION ALL "))
}

type textHit struct {
	doc   int64
	key   gen.Key
	score float64
	len   float64
}

type textResult struct {
	total  int64
	hits   []textHit
	facets []gen.Facet
	// asked are the scores of the documents asked for that the words find, on the page or not.
	asked map[int64]float64
}

func (q *textQuery) run(ctx context.Context, tx pgx.Tx, offset, limit int, facets []gen.FacetRequest, ask []int64) (*textResult, error) {
	out := &textResult{facets: make([]gen.Facet, len(facets)), asked: map[int64]float64{}}
	for i, f := range facets {
		out.facets[i] = gen.Facet{Field: f.Field, Values: []gen.FacetValue{}}
	}
	if len(q.parsed.words) == 0 {
		return out, nil
	}
	parts := []string{`SELECT -1, count(*)::bigint, ''::text COLLATE "C", 0::float8, 0::float8 FROM r`}
	last := offset + limit
	extra := q.extra()
	if len(extra) > 0 {
		last = max(last, reranked)
	}
	if limit > 0 {
		parts = append(parts, fmt.Sprintf(`(SELECT 0, d.id, d.key, t.score, t.len FROM (SELECT * FROM r ORDER BY score DESC FETCH FIRST (%s::bigint) ROWS WITH TIES) t
			CROSS JOIN LATERAL (SELECT id, key FROM doc_%d WHERE id = t.doc OFFSET 0) d ORDER BY t.score DESC, d.key LIMIT %s)`, q.arg(last), q.g.id, q.arg(last)))
	}
	if len(ask) > 0 {
		parts = append(parts, "SELECT -2, doc, '', score, 0 FROM r WHERE doc = ANY("+q.arg(ask)+")")
	}
	for k, f := range facets {
		i, field := filterField(&q.g.settings, f.Field)
		if field == nil || !field.Facet.Value {
			return nil, invalid("the index has no facet %s", f.Field)
		}
		start := tag(i, "")
		parts = append(parts, fmt.Sprintf(`(SELECT %d, count(*), substr(t, %d) COLLATE "C", 0, 0 FROM r JOIN doc_%d d ON d.id = r.doc CROSS JOIN LATERAL unnest(d.tags) t
			WHERE starts_with(t, %s) GROUP BY t ORDER BY 2 DESC, 3 LIMIT %s)`, k+1, len(start)+1, q.g.id, q.arg(start), q.arg(f.Limit.Or(10))))
	}
	rows, err := tx.Query(ctx, "WITH "+strings.Join(q.with, ",\n")+"\n"+strings.Join(parts, "\nUNION ALL\n"), q.args...)
	if err != nil {
		return nil, err
	}
	var part int
	var n int64
	var text string
	var score, length float64
	_, err = pgx.ForEachRow(rows, []any{&part, &n, &text, &score, &length}, func() error {
		switch part {
		case -1:
			out.total = n
		case -2:
			out.asked[n] = score
		case 0:
			out.hits = append(out.hits, textHit{n, gen.Key(text), score, length})
		default:
			f := &out.facets[part-1]
			f.Values = append(f.Values, gen.FacetValue{Value: text, Count: n})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// UNION ALL of PostgreSQL 18 promises no order (section 7.5).
	slices.SortFunc(out.hits, byScore)
	for _, f := range out.facets {
		slices.SortFunc(f.Values, func(a, b gen.FacetValue) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Value, b.Value))
		})
	}
	if err := q.rerank(ctx, tx, out.hits[:min(len(out.hits), reranked)], extra); err != nil {
		return nil, err
	}
	for _, h := range out.hits {
		if _, ok := out.asked[h.doc]; ok {
			out.asked[h.doc] = h.score
		}
	}
	out.hits = out.hits[min(offset, len(out.hits)):min(offset+limit, len(out.hits))]
	return out, nil
}

func byScore(a, b textHit) int {
	return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.key, b.key))
}

func (s *Store) SearchText(ctx context.Context, req *gen.SearchTextRequest) (*gen.TextHits, error) {
	out := &gen.TextHits{}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		q, err := s.textQuery(ctx, tx, g, &req.Query, &req.Filter)
		if err != nil {
			return err
		}
		r, err := q.run(ctx, tx, req.Offset.Value, req.Limit.Or(10), req.Facets, nil)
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
