package ops

import (
	"cmp"
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/ZhijieGears/search/gen"
)

const maxBatchText = 10_000_000

// row is a document as the tables of one generation hold it (migrations/00001_indexes.sql).
type row struct {
	key         string
	source      []byte
	digest      []byte
	texts       []gen.FieldText
	lens        []int32
	tags        []string
	numbers     []*string
	refs        []string
	terms       []string
	words       []string
	completions []completion
	vector      []float32
	hasVector   bool
}

type completion struct {
	key, text string
	weight    int32
}

func checkDocuments(docs []gen.Document, gs []*generation) error {
	keys := map[gen.Key]bool{}
	size := 0
	for i := range docs {
		d := &docs[i]
		if keys[d.Key] {
			return invalid("the key %q comes twice", d.Key)
		}
		keys[d.Key] = true
		for _, t := range d.Texts {
			size += utf8.RuneCountInString(t.Text)
		}
		if err := checkDocument(d, gs); err != nil {
			return err
		}
	}
	if size > maxBatchText {
		return invalid("the texts have %d code points together, more than %d", size, maxBatchText)
	}
	return nil
}

// checkDocument takes a field that one of the generations has: while an index is rebuilt with other fields, its
// documents carry those of both.
func checkDocument(d *gen.Document, gs []*generation) error {
	stored := []string{string(d.Key), string(d.Language.Value)}
	stored = append(stored, texts(d.References)...)
	seen := map[gen.Name]bool{}
	for _, t := range d.Texts {
		if seen[t.Field] {
			return invalid("%q: the text field %s comes twice", d.Key, t.Field)
		}
		seen[t.Field] = true
		if !slices.ContainsFunc(gs, func(g *generation) bool { _, ok := textField(&g.settings, t.Field); return ok }) {
			return invalid("%q: the index has no text field %s", d.Key, t.Field)
		}
		stored = append(stored, t.Text)
	}
	clear(seen)
	for _, a := range d.Attributes {
		if seen[a.Field] {
			return invalid("%q: the filter field %s comes twice", d.Key, a.Field)
		}
		seen[a.Field] = true
		if !slices.ContainsFunc(gs, func(g *generation) bool { _, f := filterField(&g.settings, a.Field); return f != nil }) {
			return invalid("%q: the index has no filter field %s", d.Key, a.Field)
		}
		for _, g := range gs {
			if _, f := filterField(&g.settings, a.Field); f != nil && f.Type != gen.FilterFieldTypeKeyword {
				if len(a.Values) > 1 {
					return invalid("%q: %s holds one value", d.Key, a.Field)
				}
				for _, v := range a.Values {
					if _, ok := numeric(f.Type, v); !ok {
						return invalid("%q: %q is no %s, which the field %s holds", d.Key, v, f.Type, a.Field)
					}
				}
			}
		}
		stored = append(stored, a.Values...)
	}
	for _, c := range d.Completions {
		stored = append(append(stored, c.Text), c.Aliases...)
	}
	for _, s := range stored {
		if err := storable(s); err != nil {
			return invalid("%q: a string holds U+0000 or is not valid UTF-8", d.Key)
		}
	}
	if v, ok := d.Vector.Get(); ok {
		return checkVector(string(d.Key), v.Model, v.Values, gs)
	}
	return nil
}

// rows analyses documents for one generation. The order is that of the keys, in which every writer takes its locks.
func (g *generation) rows(ctx context.Context, l Lexical, docs []gen.Document) ([]*row, error) {
	a := g.analyzer(l)
	out := make([]*row, len(docs))
	for i := range docs {
		var err error
		if out[i], err = g.row(ctx, a, &docs[i]); err != nil {
			return nil, err
		}
	}
	if err := addCompletions(ctx, a, out, docs); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b *row) int { return cmp.Compare(a.key, b.key) })
	return out, nil
}

func (g *generation) row(ctx context.Context, a *analyzer, d *gen.Document) (*row, error) {
	bare := *d
	bare.Vector.Reset()
	source, err := bare.MarshalJSON()
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(source)
	fields := len(g.settings.TextFields)
	r := &row{
		key: string(d.Key), source: source, digest: digest[:], texts: d.Texts,
		lens: make([]int32, fields), terms: make([]string, fields), refs: texts(d.References), tags: []string{}, words: []string{},
		numbers: make([]*string, len(g.settings.FilterFields)),
	}
	if r.refs == nil {
		r.refs = []string{}
	}
	for _, at := range d.Attributes {
		i, f := filterField(&g.settings, at.Field)
		if f == nil || len(at.Values) == 0 {
			continue
		}
		if f.Type != gen.FilterFieldTypeKeyword {
			n, _ := numeric(f.Type, at.Values[0])
			r.numbers[i] = &n
			continue
		}
		r.tags = append(r.tags, hasTag(i))
		for _, v := range at.Values {
			if t := tag(i, v); !slices.Contains(r.tags, t) {
				r.tags = append(r.tags, t)
			}
		}
	}
	for _, t := range d.Texts {
		i, ok := textField(&g.settings, t.Field)
		if !ok {
			continue
		}
		ts := tokens(t.Text)
		terms, err := a.terms(ctx, ts, string(d.Language.Value))
		if err != nil {
			return nil, err
		}
		occurrences := map[string]int32{}
		for k, term := range terms {
			occurrences[term]++
			if c, ok := character(ts[k], term); ok && c != term {
				occurrences[c]++
			}
		}
		r.words = lexemes(r.words, i, occurrences)
		r.lens[i], r.terms[i] = int32(len(terms)), inOrder(terms)
	}
	size := 0
	for _, w := range r.words {
		size += len(w)
	}
	if size > maxLexemes {
		return nil, invalid("%q has too many different words for one document; split it into parts", d.Key)
	}
	if v, ok := d.Vector.Get(); ok && g.settings.Vector.Set && g.settings.Vector.Value.Model == v.Model {
		r.vector, r.hasVector = v.Values, true
	}
	return r, nil
}

// inOrder is what phrases are looked up in: every term between two spaces.
func inOrder(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	return " " + strings.Join(terms, " ") + " "
}

func sameTexts(a, b []gen.FieldText) bool {
	sorted := func(list []gen.FieldText) []gen.FieldText {
		return slices.SortedFunc(slices.Values(list), func(a, b gen.FieldText) int { return cmp.Compare(a.Field, b.Field) })
	}
	return slices.Equal(sorted(a), sorted(b))
}
