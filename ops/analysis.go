package ops

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/clipperhouse/uax29/v2/words"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"
	"golang.org/x/text/unicode/norm"
)

// AnalysisVersion is written into every index; a change of the terms this file makes from a text raises it, and
// indexes built before say outdated (contract/openapi.yaml, Index).
const AnalysisVersion = 1

// Lexical is what the analysis uses of the lexical Gear (gear.yaml, needs).
type Lexical interface {
	Simplify(ctx context.Context, texts []string) ([]string, error)
	Pinyin(ctx context.Context, texts []string) ([][]Syllable, error)
}

// Syllable is one Chinese character with its reading, without tone marks.
type Syllable struct{ Char, Reading string }

// token is a word, or in a script that writes no spaces a pair of neighbouring characters; the last character of a
// run of them is a token alone besides. start and end are code points of the text, text is its compatibility form
// (UAX #15, NFKC).
type token struct {
	start, end   int
	text         string
	pairs, alone bool
	script       string
}

// Scripts whose words Unicode's word boundaries do not find (UAX #29, section 4: Thai, Lao, Khmer, Myanmar and
// ideographs), and hangul, whose words carry their particles.
const (
	scriptHan    = "Hani"
	scriptHangul = "Hang"
	scriptSEA    = "Thai"
)

func unspaced(r rune) string {
	switch {
	case r < 0x0E00:
		return ""
	case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana), r == 'ー', r >= 0xFF66 && r <= 0xFF9F:
		return scriptHan
	case unicode.Is(unicode.Hangul, r):
		return scriptHangul
	case unicode.In(r, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar) && unicode.In(r, unicode.L, unicode.M):
		return scriptSEA
	}
	return ""
}

func tokens(text string) []token {
	var out []token
	from, at := 0, 0
	for from < len(text) {
		r, n := utf8.DecodeRuneInString(text[from:])
		script, end, count := unspaced(r), from+n, 1
		for end < len(text) {
			r, n := utf8.DecodeRuneInString(text[end:])
			if next := unspaced(r); next != script && (script == "" || !unicode.Is(unicode.M, r)) {
				break
			}
			end += n
			count++
		}
		if script == "" {
			out = spaced(out, text[from:end], at)
		} else {
			out = paired(out, text[from:end], at, script)
		}
		from, at = end, at+count
	}
	return out
}

func paired(out []token, run string, at int, script string) []token {
	type unit struct {
		start, end int
		text       string
	}
	var units []unit
	for it := graphemes.FromString(run); it.Next(); {
		v := it.Value()
		end := at + utf8.RuneCountInString(v)
		form := norm.NFKC.String(v)
		if script == scriptSEA {
			units = append(units, unit{at, end, form})
		} else {
			for it := graphemes.FromString(form); it.Next(); {
				units = append(units, unit{at, end, it.Value()})
			}
		}
		at = end
	}
	for i, u := range units {
		alone := i+1 == len(units)
		if !alone {
			u.end, u.text = units[i+1].end, u.text+units[i+1].text
		}
		out = append(out, token{start: u.start, end: u.end, text: u.text, pairs: true, alone: alone, script: script})
	}
	return out
}

func spaced(out []token, run string, at int) []token {
	for it := words.FromString(run); it.Next(); {
		w := it.Value()
		end := at + utf8.RuneCountInString(w)
		if script, ok := scriptOf(w); ok {
			out = parts(out, token{start: at, end: end, script: script}, w)
		}
		at = end
	}
	return out
}

func scriptOf(word string) (string, bool) {
	number := false
	for _, r := range word {
		if unicode.IsLetter(r) {
			switch {
			case unicode.Is(unicode.Latin, r):
				return "Latn", true
			case unicode.Is(unicode.Cyrillic, r):
				return "Cyrl", true
			case unicode.Is(unicode.Arabic, r):
				return "Arab", true
			case unicode.Is(unicode.Greek, r):
				return "Grek", true
			case unicode.Is(unicode.Hebrew, r):
				return "Hebr", true
			case unicode.Is(unicode.Tamil, r):
				return "Taml", true
			}
			return "", true
		}
		number = number || unicode.IsNumber(r)
	}
	return "", number
}

// parts splits what the word boundaries of UAX #29 leave together but people look for on its own: file_name,
// example.com, l'homme (the elisions of French, Italian and Catalan are dropped, as the ElisionFilter of Lucene
// 10.3.2 does). Single letters between full stops stay one word, U.S.A. as usa.
func parts(out []token, t token, word string) []token {
	start := t.start
	for piece := range strings.FieldsFuncSeq(word, func(r rune) bool { return r == '_' || r == '‿' || r == '⁀' }) {
		i := strings.Index(word, piece)
		start += utf8.RuneCountInString(word[:i])
		word = word[i+len(piece):]
		p := t
		p.start = start
		start += utf8.RuneCountInString(piece)
		if head, rest, ok := cutApostrophe(piece); ok && elided(strings.ToLower(head)) {
			p.start += utf8.RuneCountInString(piece) - utf8.RuneCountInString(rest)
			piece = rest
		}
		out = dotted(out, p, piece)
	}
	return out
}

func cutApostrophe(w string) (string, string, bool) {
	i := strings.IndexAny(w, "'’＇")
	if i <= 0 {
		return "", "", false
	}
	_, n := utf8.DecodeRuneInString(w[i:])
	return w[:i], w[i+n:], i+n < len(w)
}

func elided(s string) bool {
	switch s {
	case "l", "d", "c", "j", "m", "n", "s", "t", "qu", "jusqu", "quoiqu", "lorsqu", "puisqu",
		"all", "dall", "dell", "nell", "sull", "coll", "pell", "gl", "agl", "dagl", "degl", "negl", "sugl", "un", "v":
		return true
	}
	return false
}

func dotted(out []token, t token, word string) []token {
	whole := func() []token {
		t.end = t.start + utf8.RuneCountInString(word)
		if t.text = norm.NFKC.String(word); t.text != "" {
			out = append(out, t)
		}
		return out
	}
	pieces := strings.FieldsFunc(word, func(r rune) bool { return r == '.' || r == '．' })
	if len(pieces) < 2 {
		return whole()
	}
	single := true
	for _, p := range pieces {
		r, _ := utf8.DecodeLastRuneInString(p)
		if unicode.IsDigit(r) {
			return whole()
		}
		single = single && utf8.RuneCountInString(p) == 1
	}
	if single {
		t.end = t.start + utf8.RuneCountInString(word)
		t.text = norm.NFKC.String(strings.Join(pieces, ""))
		return append(out, t)
	}
	at := t.start
	for _, p := range pieces {
		i := strings.Index(word, p)
		t.start = at + utf8.RuneCountInString(word[:i])
		at = t.start + utf8.RuneCountInString(p)
		word = word[i+len(p):]
		t.end, t.text = at, norm.NFKC.String(p)
		out = append(out, t)
	}
	return out
}

// analyzer turns the words of a text into the terms that are stored and looked up. languages are those of the
// index; a word belongs to the first of the document's language and these that is written in the word's script.
type analyzer struct {
	tags      []string
	languages []spoken
	lexical   Lexical
	fold      cases.Caser
	known     map[termKey]string
}

type termKey struct{ word, language string }

type spoken struct{ base, script string }

func newAnalyzer(languages []string, lexical Lexical) *analyzer {
	a := &analyzer{tags: languages, lexical: lexical, fold: cases.Fold(), known: map[termKey]string{}}
	for _, l := range languages {
		a.languages = append(a.languages, speak(l))
	}
	return a
}

func speak(tag string) spoken {
	t, err := language.Parse(tag)
	if err != nil {
		return spoken{}
	}
	base, _ := t.Base()
	script, _ := t.Script()
	s := spoken{base.String(), script.String()}
	switch s.script {
	case "Hans", "Hant", "Jpan", "Kore":
		s.script = scriptHan
	}
	if s.base == "cmn" || s.base == "yue" {
		s.base = "zh"
	}
	return s
}

func (a *analyzer) languageOf(t token, document spoken) string {
	if document.script == t.script {
		return document.base
	}
	for _, l := range a.languages {
		if l.script == t.script {
			return l.base
		}
	}
	return ""
}

// terms gives the term of each token as a document in that language has it. The term of a word that is too long for an index entry
// (2704 bytes, PostgreSQL 18, section 65.1.4) is its beginning.
func (a *analyzer) terms(ctx context.Context, ts []token, lang string) ([]string, error) {
	document := speak(lang)
	if lang == "" {
		document = a.languages[0]
	}
	out := make([]string, len(ts))
	var chinese []int
	for i, t := range ts {
		l := a.languageOf(t, document)
		k := termKey{t.text, l}
		term, ok := a.known[k]
		if !ok {
			term = cut(a.term(t, l), 255)
			a.known[k] = term
		}
		if out[i] = term; t.script == scriptHan && l == "zh" {
			chinese = append(chinese, i)
		}
	}
	return out, a.simplify(ctx, out, chinese)
}

// character gives the first character of a pair, or the one that stands alone. The marks that the scripts of
// South-East Asia write around a letter make their pairs say as much as a word: theirs add nothing.
func character(t token, term string) (string, bool) {
	if !t.pairs || t.script == scriptSEA || term == "" {
		return "", false
	}
	_, n := utf8.DecodeRuneInString(term)
	return term[:n], true
}

// Documents mix both ways to write Chinese, so terms are stored in the simplified one. Characters are converted one
// by one, not by phrase: a pair does not show the phrase, and it must come out the same in a query.
func (a *analyzer) simplify(ctx context.Context, terms []string, at []int) error {
	var chars []string
	for _, i := range at {
		for _, r := range terms[i] {
			if _, ok := a.known[termKey{string(r), "Hans"}]; !ok {
				a.known[termKey{string(r), "Hans"}] = string(r)
				chars = append(chars, string(r))
			}
		}
	}
	for some := range slices.Chunk(chars, 1000) {
		simple, err := a.lexical.Simplify(ctx, some)
		if err != nil {
			return err
		}
		for i, c := range some {
			a.known[termKey{c, "Hans"}] = simple[i]
		}
	}
	for _, i := range at {
		var b strings.Builder
		for _, r := range terms[i] {
			b.WriteString(a.known[termKey{string(r), "Hans"}])
		}
		terms[i] = b.String()
	}
	return nil
}

func (a *analyzer) term(t token, lang string) string {
	word := strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cf, unicode.Variation_Selector) || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, t.text)
	if t.pairs {
		return a.fold.String(word)
	}
	if lang == "tr" {
		word = strings.ToLowerSpecial(unicode.TurkishCase, word)
	}
	word = a.fold.String(word)
	if lang == "ru" {
		// The Russian stemmer expects ё written as е (https://snowballstem.org/algorithms/russian/stemmer.html).
		word = strings.ReplaceAll(word, "ё", "е")
	}
	return unaccent(stem(lang, word))
}

func (a *analyzer) plain(word string) string { return unaccent(a.fold.String(norm.NFKC.String(word))) }

func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// unaccent removes the marks of the alphabets whose letters stand without them, and writes the letters that Unicode
// does not decompose as the ASCIIFoldingFilter of Lucene 10.3.2 does. Stems are taken before, with the accents. й stays: it is
// another letter than и, not one with an accent. In other scripts the marks are vowels.
func unaccent(s string) string {
	ascii := true
	for i := 0; i < len(s) && ascii; i++ {
		ascii = s[i] < utf8.RuneSelf
	}
	if ascii {
		return s
	}
	var b strings.Builder
	alphabet := false
	for _, r := range norm.NFC.String(s) {
		if r == 'й' {
			b.WriteRune(r)
			alphabet = true
			continue
		}
		for _, r := range norm.NFD.String(string(r)) {
			if unicode.Is(unicode.M, r) {
				if !alphabet {
					b.WriteRune(r)
				}
				continue
			}
			alphabet = unicode.In(r, unicode.Latin, unicode.Cyrillic, unicode.Greek, unicode.Arabic, unicode.Hebrew)
			switch r {
			case 'ø':
				b.WriteByte('o')
			case 'đ', 'ð':
				b.WriteByte('d')
			case 'ł':
				b.WriteByte('l')
			case 'ı':
				b.WriteByte('i')
			case 'ħ':
				b.WriteByte('h')
			case 'æ':
				b.WriteString("ae")
			case 'œ':
				b.WriteString("oe")
			case 'þ':
				b.WriteString("th")
			case 'ـ':
			default:
				b.WriteRune(r)
			}
		}
	}
	return norm.NFC.String(b.String())
}
