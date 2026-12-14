package ops

import (
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/ZhijieGears/search/gen"
)

const maxWords = 64

// word is one word of a query. A document has it when it has one of its terms, or a term in one of its ranges; if no
// visible document has, one of the others counts.
type word struct {
	terms    []string
	prefixes []string
	others   []string
	// instead are those of the others that visible documents have, once settle has found that none has the word.
	instead  []string
	required bool
	// single is a character that stands alone in the query; a document has it wherever a pair begins with it.
	single bool
	// phraseOnly words are in a phrase and nowhere else in the query; alone they are no match.
	phraseOnly bool
}

// phrase is a run of words in each way the languages of the query write it. With open the last one is a character that
// may be the first of a pair.
type phrase struct {
	ways [][]string
	open bool
}

type parsed struct {
	words []word
	// characters are those of the text that are compared by pairs, each in every way to write it.
	characters [][]string
	phrases    []phrase
	exclude    []phrase
}

type variants struct {
	tokens []token
	// byLanguage has the terms of the tokens as a document in that language has them.
	byLanguage [][]string
}

func (a *analyzer) variants(ctx context.Context, ts []token, languages []string) (*variants, error) {
	v := &variants{tokens: ts}
	for _, l := range languages {
		t, err := a.terms(ctx, v.tokens, l)
		if err != nil {
			return nil, err
		}
		v.byLanguage = append(v.byLanguage, t)
	}
	return v, nil
}

// withoutEnds leaves out the characters that end a run of pairs, being in the pair before; from is the first token it
// looks at.
func withoutEnds(ts []token, from int) []token {
	out := slices.Clone(ts[:from])
	for i := from; i < len(ts); i++ {
		if !ts[i].alone || i == 0 || !ts[i-1].pairs || ts[i-1].alone {
			out = append(out, ts[i])
		}
	}
	return out
}

func (v *variants) of(i int) []string {
	var out []string
	for _, l := range v.byLanguage {
		if !slices.Contains(out, l[i]) {
			out = append(out, l[i])
		}
	}
	return out
}

func (v *variants) characters() [][]string {
	var out [][]string
	for i, t := range v.tokens {
		var ways []string
		for _, l := range v.byLanguage {
			if c, ok := character(t, l[i]); ok && !slices.Contains(ways, c) {
				ways = append(ways, c)
			}
		}
		if ways != nil && len(out) < maxWords && !slices.ContainsFunc(out, func(o []string) bool { return slices.Equal(o, ways) }) {
			out = append(out, ways)
		}
	}
	return out
}

func (a *analyzer) parse(ctx context.Context, q *gen.TextQuery) (*parsed, error) {
	languages := texts(q.Languages)
	if languages == nil {
		languages = a.tags
	}
	for _, s := range slices.Concat([]string{q.Text}, q.Phrases, q.Exclude) {
		if err := storable(s); err != nil {
			return nil, err
		}
	}
	out := &parsed{}
	add := func(w word) {
		for i := range out.words {
			if slices.Equal(out.words[i].terms, w.terms) {
				out.words[i].prefixes = append(out.words[i].prefixes, w.prefixes...)
				out.words[i].required = out.words[i].required || w.required
				out.words[i].phraseOnly = out.words[i].phraseOnly && w.phraseOnly
				return
			}
		}
		if len(out.words) < maxWords {
			out.words = append(out.words, w)
		}
	}
	ts := tokens(q.Text)
	whole, err := a.variants(ctx, ts, languages)
	if err != nil {
		return nil, err
	}
	out.characters = whole.characters()
	v, err := a.variants(ctx, withoutEnds(ts, 0), languages)
	if err != nil {
		return nil, err
	}
	for i, t := range v.tokens {
		w := word{terms: v.of(i), required: q.Match.Value == gen.TextQueryMatchAll, single: t.alone && t.script != scriptSEA}
		if t.script == "Latn" && slices.Contains(languages, "de") {
			w.terms = append(w.terms, a.umlauts(t)...)
		}
		if t.alone {
			w.prefixes = w.terms
		}
		if i == len(v.tokens)-1 && q.Prefix.Value && !t.pairs {
			w.prefixes = append(w.prefixes, cut(a.plain(t.text), 255))
			w.others = append(w.others, beginnings(a.plain(t.text))...)
		}
		if q.Typos.Value && !t.pairs {
			for _, near := range misspelt(a.plain(t.text)) {
				for _, l := range languages {
					term := a.term(token{text: near, script: t.script}, a.languageOf(t, speak(l)))
					if !slices.Contains(w.others, term) {
						w.others = append(w.others, term)
					}
				}
			}
		}
		add(w)
	}
	if out.phrases, err = a.phrases(ctx, q.Phrases, languages); err != nil {
		return nil, err
	}
	for _, p := range q.Phrases {
		v, err := a.variants(ctx, withoutEnds(tokens(p), 0), languages)
		if err != nil {
			return nil, err
		}
		for i := range v.tokens {
			w := word{terms: v.of(i), phraseOnly: true, single: v.tokens[i].alone && v.tokens[i].script != scriptSEA}
			if v.tokens[i].alone {
				w.prefixes = w.terms
			}
			add(w)
		}
	}
	out.exclude, err = a.phrases(ctx, q.Exclude, languages)
	return out, err
}

func (a *analyzer) phrases(ctx context.Context, list, languages []string) ([]phrase, error) {
	var out []phrase
	for _, s := range list {
		ts := tokens(s)
		if len(ts) == 0 {
			return nil, invalid("the phrase %q has no word", s)
		}
		// Inside the phrase the character that ends a run stands between its neighbours, as in the documents.
		v, err := a.variants(ctx, withoutEnds(ts, len(ts)-1), languages)
		if err != nil {
			return nil, err
		}
		p := phrase{open: v.tokens[len(v.tokens)-1].alone}
		for _, way := range v.byLanguage {
			if !slices.ContainsFunc(p.ways, func(w []string) bool { return slices.Equal(w, way) }) {
				p.ways = append(p.ways, way)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// umlauts gives the two ways to write a German umlaut without one, Mueller and Muller for Müller; the words of the
// documents have lost theirs to the second.
func (a *analyzer) umlauts(t token) []string {
	lower := a.fold.String(t.text)
	var out []string
	for _, other := range []string{
		strings.NewReplacer("ä", "ae", "ö", "oe", "ü", "ue").Replace(lower),
		strings.NewReplacer("ae", "ä", "oe", "ö", "ue", "ü").Replace(lower),
	} {
		if other != lower {
			out = append(out, unaccent(stem("de", other)))
		}
	}
	return out
}

// beginnings gives the terms that a word whose end is still to be typed may have: the stem of running is run, which
// does not begin with runni.
func beginnings(s string) []string {
	var out []string
	r := []rune(s)
	for n := len(r) - 1; n >= 3 && n >= len(r)-3; n-- {
		out = append(out, string(r[:n]))
	}
	return out
}

func alphabet(word string) string {
	s, _ := scriptOf(word)
	switch s {
	case "Latn":
		return "abcdefghijklmnopqrstuvwxyz"
	case "Cyrl":
		return "абвгдежзийклмнопрстуфхцчшщъыьэюяєіїґјљњћђџў"
	case "Grek":
		return "αβγδεζηθικλμνξοπρστυφχψως"
	case "Hebr":
		return "אבגדהוזחטיךכלםמןנסעףפץצקרשת"
	case "Arab":
		return "ءابةتثجحخدذرزسشصضطظعغفقكلمنهويىپچژکگی"
	}
	return ""
}

// misspelt gives every word one edit away in the sense of Damerau (1964, https://doi.org/10.1145/363958.363994): a letter wrong,
// missing, added, or two neighbours swapped.
func misspelt(s string) []string {
	letters := []rune(alphabet(s))
	w := []rune(s)
	if len(letters) == 0 || len(w) < 4 || len(w) > 40 || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) }) {
		return nil
	}
	var out []string
	add := func(parts ...[]rune) { out = append(out, string(slices.Concat(parts...))) }
	for i := range w {
		add(w[:i], w[i+1:])
		if i+1 < len(w) {
			add(w[:i], []rune{w[i+1], w[i]}, w[i+2:])
		}
		for _, l := range letters {
			add(w[:i], []rune{l}, w[i+1:])
			add(w[:i], []rune{l}, w[i:])
		}
	}
	for _, l := range letters {
		add(w, []rune{l})
	}
	return out
}
