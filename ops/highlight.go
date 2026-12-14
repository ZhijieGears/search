package ops

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/ZhijieGears/search/gen"
)

// marker finds the words of a query in the texts of the documents it found, by analysing them again.
type marker struct {
	analyzer *analyzer
	fields   []gen.Name
	terms    map[string]int
	prefixes []string
	owner    []int
	phrases  []phrase
	length   int
	excerpts int
}

func (s *Store) marker(g *generation, q *textQuery, r *textResult, h gen.OptHighlight) (*marker, error) {
	if !h.Set {
		return nil, nil
	}
	m := &marker{analyzer: g.analyzer(s.lexical), terms: map[string]int{}, phrases: q.parsed.phrases, length: h.Value.Length.Or(200), excerpts: h.Value.Excerpts.Or(1)}
	for _, f := range h.Value.Fields {
		i, ok := textField(&g.settings, f)
		if !ok || !slices.Contains(q.fields, i) {
			return nil, invalid("%s is no text field the query searches", f)
		}
		m.fields = append(m.fields, f)
	}
	if h.Value.Fields == nil {
		for _, i := range q.fields {
			m.fields = append(m.fields, g.settings.TextFields[i])
		}
	}
	for i, w := range q.parsed.words {
		if w.phraseOnly {
			continue
		}
		list := w.terms
		if slices.Contains(r.others, int32(i)) {
			list = w.others
		} else {
			for _, p := range w.prefixes {
				m.prefixes, m.owner = append(m.prefixes, p), append(m.owner, i)
			}
		}
		for _, t := range list {
			if _, ok := m.terms[t]; !ok {
				m.terms[t] = i
			}
		}
	}
	return m, nil
}

// found is a run of the text that is to be marked, with the word of the query it stands for.
type found struct{ start, end, word int }

func (m *marker) mark(ctx context.Context, d *gen.Document, out *[]gen.Excerpt) error {
	if m == nil || d == nil {
		return nil
	}
	*out = []gen.Excerpt{}
	for _, f := range m.fields {
		i := slices.IndexFunc(d.Texts, func(t gen.FieldText) bool { return t.Field == f })
		if i < 0 {
			continue
		}
		text := d.Texts[i].Text
		ts := tokens(text)
		terms, err := m.analyzer.terms(ctx, ts, string(d.Language.Value))
		if err != nil {
			return err
		}
		*out = append(*out, m.cut(f, []rune(text), ts, m.find(ts, terms))...)
	}
	return nil
}

func (m *marker) find(ts []token, terms []string) []found {
	var out []found
	for i, t := range ts {
		word, ok := m.terms[terms[i]]
		for k := 0; !ok && k < len(m.prefixes); k++ {
			word, ok = m.owner[k], strings.HasPrefix(terms[i], m.prefixes[k])
		}
		if ok {
			end := t.end
			if t.pairs && !t.alone && m.single(terms[i]) {
				end = ts[i+1].start
			}
			out = append(out, found{t.start, end, word})
		}
	}
	for k, p := range m.phrases {
		for _, way := range p.ways {
			for i := 0; i+len(way) <= len(ts); i++ {
				if same(terms[i:i+len(way)], way, p.open) {
					last := ts[i+len(way)-1]
					end := last.end
					if p.open && !last.alone {
						end = ts[i+len(way)].start
					}
					out = append(out, found{ts[i].start, end, -1 - k})
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b found) int { return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.end, b.end)) })
	return out
}

// single says that the pair was found by its first character alone.
func (m *marker) single(term string) bool {
	if _, ok := m.terms[term]; ok {
		return false
	}
	for _, p := range m.prefixes {
		if strings.HasPrefix(term, p) && p != term {
			return true
		}
	}
	return false
}

func same(terms, way []string, open bool) bool {
	last := len(way) - 1
	for i, w := range way {
		if terms[i] != w && (i != last || !open || !strings.HasPrefix(terms[i], w)) {
			return false
		}
	}
	return true
}

// cut chooses the windows of the text with the most different words, then the most of them, then the first.
func (m *marker) cut(field gen.Name, text []rune, ts []token, marks []found) []gen.Excerpt {
	var out []gen.Excerpt
	taken := make([]bool, len(marks))
	for len(out) < m.excerpts {
		best, bestEnd, bestWords, bestMarks := -1, 0, 0, 0
		for i, f := range marks {
			if taken[i] {
				continue
			}
			words := map[int]bool{}
			n := 0
			k := i
			for ; k < len(marks) && !taken[k] && marks[k].end-f.start <= m.length; k++ {
				words[marks[k].word] = true
				n++
			}
			if n == 0 {
				// One word longer than an excerpt may be.
				n, k = 1, i+1
			}
			if len(words) > bestWords || (len(words) == bestWords && n > bestMarks) {
				best, bestEnd, bestWords, bestMarks = i, k, len(words), n
			}
		}
		if best < 0 {
			break
		}
		start, end := m.window(text, ts, marks[best].start, marks[bestEnd-1].end)
		e := gen.Excerpt{Field: field, Matches: []gen.Range{}}
		for i, f := range marks {
			if f.start < start || f.end > end {
				continue
			}
			if taken[i] = true; len(e.Matches) > 0 && e.Matches[len(e.Matches)-1].End >= f.start {
				last := &e.Matches[len(e.Matches)-1]
				last.End = max(last.End, f.end)
				continue
			}
			e.Matches = append(e.Matches, gen.Range{Start: f.start, End: f.end})
		}
		e.Start, e.Text = start, string(text[start:end])
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b gen.Excerpt) int { return cmp.Compare(a.Start, b.Start) })
	return out
}

// window widens the run of marks evenly to the length of an excerpt, and then back to whole words.
func (m *marker) window(text []rune, ts []token, start, end int) (int, int) {
	if len(text) <= m.length {
		return 0, len(text)
	}
	first, last := start, end
	room := max(0, m.length-(end-start))
	start = max(0, start-room/2)
	end = min(len(text), max(end, start+m.length))
	start = min(start, max(0, min(first, end-m.length)))
	for _, t := range ts {
		if t.pairs {
			continue
		}
		if t.start < start && t.end > start {
			start = min(t.end, first)
		}
		if t.start < end && t.end > end {
			end = max(t.start, last)
		}
	}
	for start < first && unicode.IsSpace(text[start]) {
		start++
	}
	for end > last && unicode.IsSpace(text[end-1]) {
		end--
	}
	return start, end
}
