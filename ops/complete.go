package ops

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search/gen"
)

// A completion is found through keys, each beginning at one of its words: in its own letters, in pinyin, and by the
// initials of the pinyin. The first byte tells them apart.
const (
	keyText     = "t"
	keyPinyin   = "p"
	keyInitials = "i"

	maxStarts = 32
	maxKey    = 255
)

func (a *analyzer) chinese() bool {
	return slices.ContainsFunc(a.languages, func(s spoken) bool { return s.base == "zh" })
}

// typed brings a text to the letters completions are compared in.
func (a *analyzer) typed(ctx context.Context, texts []string) ([]string, error) {
	out := make([]string, len(texts))
	all := make([]int, len(texts))
	for i, t := range texts {
		all[i], out[i] = i, strings.Join(strings.Fields(a.plain(t)), " ")
	}
	if !a.chinese() {
		return out, nil
	}
	return out, a.simplify(ctx, out, all)
}

func addCompletions(ctx context.Context, a *analyzer, rows []*row, docs []gen.Document) error {
	type entry struct {
		row    *row
		text   string
		weight int
	}
	var entries []entry
	var written []string
	for i, d := range docs {
		for _, c := range d.Completions {
			for _, t := range append([]string{c.Text}, c.Aliases...) {
				entries = append(entries, entry{rows[i], c.Text, c.Weight.Or(1)})
				written = append(written, t)
			}
		}
	}
	letters, err := a.typed(ctx, written)
	if err != nil {
		return err
	}
	sounds := make([][]Syllable, len(written))
	if a.chinese() {
		var at []int
		var han []string
		for i, t := range letters {
			if strings.ContainsFunc(t, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
				at, han = append(at, i), append(han, t)
			}
		}
		for some := range slices.Chunk(at, 1000) {
			s, err := a.lexical.Pinyin(ctx, han[:len(some)])
			if err != nil {
				return err
			}
			han = han[len(some):]
			for k, i := range some {
				sounds[i] = s[k]
			}
		}
	}
	for i, e := range entries {
		for _, k := range completionKeys(letters[i], sounds[i]) {
			c := completion{k, e.text, int32(e.weight)}
			if !slices.Contains(e.row.completions, c) {
				e.row.completions = append(e.row.completions, c)
			}
		}
	}
	return nil
}

func completionKeys(text string, sounds []Syllable) []string {
	var out []string
	runes := []rune(text)
	full, initials := spell(runes, sounds)
	starts := 0
	last := -1
	for _, t := range tokens(text) {
		if t.start == last || starts == maxStarts {
			continue
		}
		last = t.start
		starts++
		out = append(out, cut(keyText+string(runes[t.start:]), maxKey))
		if len(sounds) > 0 {
			out = append(out, cut(keyPinyin+strings.Join(full[t.start:], ""), maxKey), cut(keyInitials+strings.Join(initials[t.start:], ""), maxKey))
		}
	}
	return out
}

// spell writes each character in pinyin and as its initial; letters and digits stand for themselves.
func spell(runes []rune, sounds []Syllable) (full, initials []string) {
	full, initials = make([]string, len(runes)), make([]string, len(runes))
	for i, r := range runes {
		switch {
		case len(sounds) > 0 && sounds[0].Char == string(r):
			// ü is typed as v (GB/T 15834 has no key for it; the input methods of Windows and macOS take v).
			full[i] = strings.ReplaceAll(sounds[0].Reading, "ü", "v")
			_, n := utf8.DecodeRuneInString(full[i])
			initials[i] = full[i][:n]
			sounds = sounds[1:]
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			full[i], initials[i] = string(r), string(r)
		}
	}
	return full, initials
}

func (a *analyzer) completionRanges(ctx context.Context, text string) ([]string, error) {
	letters, err := a.typed(ctx, []string{text})
	if err != nil || letters[0] == "" {
		return nil, err
	}
	out := []string{keyText + letters[0]}
	var han, latin bool
	for _, r := range letters[0] {
		han = han || unicode.Is(unicode.Han, r)
		latin = latin || (r >= 'a' && r <= 'z')
	}
	if !latin || !a.chinese() {
		return out, nil
	}
	var sounds []Syllable
	if han {
		s, err := a.lexical.Pinyin(ctx, letters)
		if err != nil {
			return nil, err
		}
		sounds = s[0]
	}
	full, _ := spell([]rune(letters[0]), sounds)
	spelled := strings.Join(full, "")
	out = append(out, keyPinyin+spelled)
	if !han {
		out = append(out, keyInitials+spelled)
	}
	return out, nil
}

// after gives the first string that does not begin with s, in the order of code points, which is that of the
// collation C in UTF-8 (PostgreSQL 18, section 23.2).
func after(s string) string {
	r := []rune(s)
	for len(r) > 0 {
		last := r[len(r)-1]
		if last < unicode.MaxRune {
			last++
			if last >= 0xD800 && last <= 0xDFFF {
				last = 0xE000
			}
			return string(append(r[:len(r)-1], last))
		}
		r = r[:len(r)-1]
	}
	return ""
}

func (s *Store) Complete(ctx context.Context, req *gen.CompleteRequest) (*gen.Completions, error) {
	if err := storable(req.Text); err != nil {
		return nil, err
	}
	out := &gen.Completions{Completions: []gen.Completion{}}
	err := s.read(ctx, req.Index, func(tx pgx.Tx, g *generation) error {
		q := &query{}
		where, err := q.where(&req.Filter, &g.settings)
		if err != nil {
			return err
		}
		ranges, err := g.analyzer(s.lexical).completionRanges(ctx, req.Text)
		if err != nil || len(ranges) == 0 {
			return err
		}
		keys := make([]string, len(ranges))
		for i, r := range ranges {
			r = cut(r, maxKey)
			keys[i] = "(c.key >= " + q.arg(r) + " AND c.key < " + q.arg(after(r)) + ")"
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT c.text, max(c.weight) FROM completion_%d c JOIN doc_%d d ON d.id = c.doc
			WHERE (%s) AND %s GROUP BY c.text ORDER BY 2 DESC, 1 LIMIT %s`, g.id, g.id, strings.Join(keys, " OR "), where, q.arg(req.Limit.Or(10))), q.args...)
		if err != nil {
			return err
		}
		out.Completions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (c gen.Completion, err error) {
			return c, r.Scan(&c.Text, &c.Weight)
		})
		return err
	})
	return out, err
}
