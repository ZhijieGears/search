package main

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

// piece is a stretch of text with the term it is found by; term is empty for what stands between words.
type piece struct{ text, term string }

// term of a text with its position in code points.
type term struct {
	name       string
	start, end int
}

type field struct {
	name  string
	text  string
	terms []term
	// pairs says that each term begins with the character at its place.
	pairs bool
}

func compose(name string, pieces []piece) field {
	f := field{name: name}
	at := 0
	for _, p := range pieces {
		n := len([]rune(p.text))
		if p.term != "" {
			f.terms = append(f.terms, term{p.term, at, at + n})
		}
		f.text += p.text
		at += n
	}
	return f
}

// pairs is a text in a script without spaces: each two neighbours of a run, and the last one alone.
func pairs(name, text string, simple map[rune]rune) field {
	f := field{name: name, text: text, pairs: true}
	r := []rune(text)
	apart := func(i int) bool { return i >= len(r) || strings.ContainsRune("，。 、！", r[i]) }
	for i := range r {
		if apart(i) {
			continue
		}
		end := i + 2
		if apart(i + 1) {
			end = i + 1
		}
		name := ""
		for _, c := range r[i:end] {
			if s, ok := simple[c]; ok {
				c = s
			}
			name += string(c)
		}
		f.terms = append(f.terms, term{name, i, end})
	}
	return f
}

type document struct {
	key        string
	fields     []field
	attributes map[string][]string
	references []string
	vector     []float64
}

func (d *document) field(name string) *field {
	for i := range d.fields {
		if d.fields[i].name == name {
			return &d.fields[i]
		}
	}
	return &field{}
}

func (d *document) request(order []string, model string) object {
	out := object{"key": d.key}
	var texts []object
	for _, f := range d.fields {
		texts = append(texts, object{"field": f.name, "text": f.text})
	}
	if texts != nil {
		out["texts"] = texts
	}
	if a := d.listed(order); a != nil {
		out["attributes"] = a
	}
	if d.references != nil {
		out["references"] = d.references
	}
	if d.vector != nil && model != "" {
		out["vector"] = object{"model": model, "values": d.vector}
	}
	return out
}

func (d *document) listed(order []string) []object {
	var out []object
	for _, n := range order {
		if v, ok := d.attributes[n]; ok {
			out = append(out, object{"field": n, "values": v})
		}
	}
	return out
}

// condition says whether a document may be seen, beside the filter that says it in a request.
type condition struct {
	request object
	holds   func(d *document) bool
}

func in(field string, values ...string) condition {
	return condition{object{"field": field, "in": append([]string{}, values...)}, func(d *document) bool {
		return slices.ContainsFunc(d.attributes[field], func(v string) bool { return slices.Contains(values, v) })
	}}
}

func exists(field string, yes bool) condition {
	return condition{object{"field": field, "exists": yes}, func(d *document) bool { return (len(d.attributes[field]) > 0) == yes }}
}

// between compares through value, which brings the strings of the field into an order.
func between(field, from, to string, value func(string) float64) condition {
	r := object{"field": field}
	if from != "" {
		r["from"] = from
	}
	if to != "" {
		r["to"] = to
	}
	return condition{r, func(d *document) bool {
		v := d.attributes[field]
		return len(v) > 0 && (from == "" || value(v[0]) >= value(from)) && (to == "" || value(v[0]) < value(to))
	}}
}

func requests(list []condition) []object {
	out := []object{}
	for _, c := range list {
		out = append(out, c.request)
	}
	return out
}

func all(list ...condition) condition {
	return condition{object{"all": requests(list)}, func(d *document) bool {
		return !slices.ContainsFunc(list, func(c condition) bool { return !c.holds(d) })
	}}
}

func either(list ...condition) condition {
	return condition{object{"any": requests(list)}, func(d *document) bool {
		return slices.ContainsFunc(list, func(c condition) bool { return c.holds(d) })
	}}
}

func not(c condition) condition {
	return condition{object{"not": c.request}, func(d *document) bool { return !c.holds(d) }}
}

// asked is one word of a query: any of the terms, a term beginning with one of the prefixes, and, if no document let
// through has any of those, any of the others.
type asked struct {
	terms, prefixes, others []string
	phraseOnly              bool
	// single is one character, which every pair beginning with it has.
	single bool
}

func (a asked) is(t string, others bool) bool {
	if a.single {
		return strings.HasPrefix(t, a.terms[0])
	}
	if others {
		return slices.Contains(a.others, t)
	}
	return slices.Contains(a.terms, t) || slices.ContainsFunc(a.prefixes, func(p string) bool { return strings.HasPrefix(t, p) })
}

type search struct {
	words           []asked
	characters      [][]string
	phrases         [][]string
	exclude         [][]string
	every           bool
	fields          []string
	weights         map[string]float64
	condition       condition
	offset, limit   int
	facets          []string
	facetLimit      int
	mark            bool
	includeFields   []string
	attributesOrder []string
}

type scored struct {
	doc   *document
	score float64
}

// steps are the counts of a word in a field that the contract tells apart.
func steps(n int) float64 {
	last := 0
	for _, c := range []int{1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 16, 24, 32, 64, 128} {
		if n >= c {
			last = c
		}
	}
	return float64(last)
}

func rounded(x, unit float64) float64 { return math.Round(x*unit) / unit }

// text ranks by BM25F as contract/openapi.yaml gives it, with the statistics of the documents let through.
func text(docs []*document, s *search) []scored {
	visible := slices.DeleteFunc(slices.Clone(docs), func(d *document) bool { return !s.condition.holds(d) })
	weight := func(f string) float64 {
		if w, ok := s.weights[f]; ok {
			return w
		}
		return 1
	}
	n, total := 0.0, 0.0
	length := map[*document]float64{}
	for _, d := range visible {
		for _, f := range s.fields {
			length[d] += weight(f) * float64(len(d.field(f).terms))
		}
		if length[d] > 0 {
			n++
			total += length[d]
		}
	}
	mean := total / n
	score := map[*document]float64{}
	matched := map[*document]int{}
	for _, w := range s.words {
		counts := map[*document]float64{}
		for _, others := range []bool{false, true} {
			if len(counts) > 0 {
				break
			}
			for _, d := range visible {
				for _, f := range s.fields {
					// Each way to write a word is counted for itself; a beginning or a word with a typo counts once.
					if others || w.single || w.prefixes != nil {
						if slices.ContainsFunc(d.field(f).terms, func(t term) bool { return w.is(t.name, others) }) {
							counts[d] += weight(f)
						}
						continue
					}
					for _, way := range w.terms {
						if k := occurrences(d.field(f), func(t string) bool { return t == way }); k > 0 {
							counts[d] += weight(f) * steps(k)
						}
					}
				}
			}
		}
		rare := math.Log(1 + (n-float64(len(counts))+0.5)/(float64(len(counts))+0.5))
		for d, tf := range counts {
			score[d] += rare * tf * 2.2 / (tf + 1.2*(0.25+0.75*length[d]/mean))
			matched[d]++
		}
	}
	var out []scored
	for d, x := range score {
		if s.every && matched[d] < len(s.words) {
			continue
		}
		if slices.ContainsFunc(s.phrases, func(p []string) bool { return len(s.runs(d, p)) == 0 }) ||
			slices.ContainsFunc(s.exclude, func(p []string) bool { return len(s.runs(d, p)) > 0 }) {
			continue
		}
		out = append(out, scored{d, rounded(x, 1e6)})
	}
	// The characters of pairs, among the documents found: there are never more than the 1000 of the contract here.
	for _, c := range s.characters {
		counts := map[*document]float64{}
		for _, h := range out {
			for _, f := range s.fields {
				for _, way := range c {
					if k := occurrences(h.doc.field(f), func(t string) bool { return strings.HasPrefix(t, way) }); k > 0 && h.doc.field(f).pairs {
						counts[h.doc] += weight(f) * steps(k)
					}
				}
			}
		}
		rare := math.Log(1 + (float64(len(out)-len(counts))+0.5)/(float64(len(counts))+0.5))
		for i, h := range out {
			tf := counts[h.doc]
			out[i].score += rare * tf * 2.2 / (tf + 1.2*(0.25+0.75*length[h.doc]/mean))
		}
	}
	for i := range out {
		out[i].score = rounded(out[i].score, 1e6)
	}
	slices.SortFunc(out, func(a, b scored) int { return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.doc.key, b.doc.key)) })
	return out
}

func occurrences(f *field, is func(string) bool) int {
	n := 0
	for _, t := range f.terms {
		if is(t.name) {
			n++
		}
	}
	return n
}

// runs finds a phrase: its terms one after the other in one field.
func (s *search) runs(d *document, phrase []string) map[string][][2]int {
	out := map[string][][2]int{}
	for _, f := range s.fields {
		terms := d.field(f).terms
		for i := 0; i+len(phrase) <= len(terms); i++ {
			same := true
			for k, p := range phrase {
				same = same && terms[i+k].name == p
			}
			if same {
				out[f] = append(out[f], [2]int{terms[i].start, terms[i+len(phrase)-1].end})
			}
		}
	}
	return out
}

func (s *search) marks(docs []*document, d *document) []object {
	out := []object{}
	others := map[int]bool{}
	for i, w := range s.words {
		others[i] = !slices.ContainsFunc(docs, func(d *document) bool {
			return s.condition.holds(d) && slices.ContainsFunc(s.fields, func(f string) bool {
				return slices.ContainsFunc(d.field(f).terms, func(t term) bool { return w.is(t.name, false) })
			})
		})
	}
	for _, name := range s.fields {
		f := d.field(name)
		covered := make([]bool, len([]rune(f.text))+1)
		cover := func(start, end int) {
			for i := start; i < end; i++ {
				covered[i] = true
			}
		}
		for _, t := range f.terms {
			for i, w := range s.words {
				if !w.phraseOnly && w.is(t.name, others[i]) {
					if w.single {
						cover(t.start, t.start+1)
					} else {
						cover(t.start, t.end)
					}
				}
			}
		}
		for _, p := range s.phrases {
			for _, r := range s.runs(d, p)[name] {
				cover(r[0], r[1])
			}
		}
		ranges := []object{}
		for i := 0; i < len(covered); i++ {
			if covered[i] {
				start := i
				for covered[i] {
					i++
				}
				ranges = append(ranges, object{"start": start, "end": i})
			}
		}
		if len(ranges) > 0 {
			out = append(out, object{"field": name, "start": 0, "text": f.text, "matches": ranges})
		}
	}
	return out
}

const near = 1e-5

func (s *search) respond(docs []*document) object {
	found := text(docs, s)
	hits := []object{}
	for _, h := range found[min(s.offset, len(found)):min(s.offset+s.limit, len(found))] {
		hit := object{"key": h.doc.key, "score": h.score, "tolerance": near}
		if s.mark {
			hit["highlights"] = s.marks(docs, h.doc)
		}
		if c := h.doc.content(s.includeFields, s.attributesOrder); c != nil {
			hit["content"] = c
		}
		hits = append(hits, hit)
	}
	facets := []object{}
	for _, f := range s.facets {
		facets = append(facets, object{"field": f, "values": count(found, f, s.facetLimit)})
	}
	return object{"total": len(found), "hits": hits, "facets": facets}
}

func (d *document) content(include, order []string) object {
	if include == nil {
		return nil
	}
	out := object{}
	r := d.request(order, "")
	for _, i := range include {
		if out[i] = r[i]; r[i] == nil {
			out[i] = []object{}
		}
	}
	return out
}

func count(found []scored, field string, limit int) []object {
	counts := map[string]int{}
	for _, h := range found {
		for _, v := range h.doc.attributes[field] {
			counts[v]++
		}
	}
	values := []string{}
	for v := range counts {
		values = append(values, v)
	}
	slices.SortFunc(values, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b)) })
	out := []object{}
	for _, v := range values[:min(len(values), limit)] {
		out = append(out, object{"value": v, "count": counts[v]})
	}
	return out
}

func distance(kind string, a, b []float64) float64 {
	dot, aa, bb, square := 0.0, 0.0, 0.0, 0.0
	for i := range a {
		dot += a[i] * b[i]
		aa += a[i] * a[i]
		bb += b[i] * b[i]
		square += (a[i] - b[i]) * (a[i] - b[i])
	}
	switch kind {
	case "cosine":
		return 1 - dot/math.Sqrt(aa*bb)
	case "inner_product":
		return -dot
	}
	return math.Sqrt(square)
}

// nearest compares the vector with that of every document let through.
func nearest(docs []*document, kind string, v []float64, c condition, limit int) []scored {
	out := []scored{}
	for _, d := range docs {
		if d.vector != nil && c.holds(d) {
			out = append(out, scored{d, distance(kind, v, d.vector)})
		}
	}
	slices.SortFunc(out, func(a, b scored) int {
		if math.Abs(a.score-b.score) > 1e-9 {
			return cmp.Compare(a.score, b.score)
		}
		return cmp.Compare(a.doc.key, b.doc.key)
	})
	return out[:min(limit, len(out))]
}
