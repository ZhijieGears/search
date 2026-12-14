package main

import (
	"context"
	"math"
	"slices"
	"strings"
	"unicode"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database/dbtest"
	"github.com/ZhijieGears/gearkit/go/datapack"
	"github.com/ZhijieGears/lexical"
	lexicalgen "github.com/ZhijieGears/lexical/gen"
	"golang.org/x/text/unicode/norm"

	"os"
	"path/filepath"

	"github.com/ZhijieGears/search"
)

// split makes the words of a text; what it compares is only the ways to cut text without spaces.
type split func(ctx context.Context, text string) ([]string, error)

// runs calls f with each run of characters written without spaces, or of other letters and digits.
func runs(text string, f func(run string, unspaced bool) error) error {
	kind := func(r rune) int {
		switch {
		case unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || r == 'ー':
			return 2
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			return 1
		}
		return 0
	}
	text = strings.ToLower(norm.NFKC.String(text))
	start, last := 0, 0
	for i, r := range text + "\n" {
		if k := kind(r); k != last {
			if last > 0 {
				if err := f(text[start:i], last == 2); err != nil {
					return err
				}
			}
			start, last = i, k
		}
	}
	return nil
}

func pairsOf(string) (split, error) {
	return func(_ context.Context, text string) ([]string, error) {
		var out []string
		err := runs(text, func(run string, unspaced bool) error {
			r := []rune(run)
			if !unspaced || len(r) < 2 {
				out = append(out, run)
				return nil
			}
			for i := range len(r) - 1 {
				out = append(out, string(r[i:i+2]))
			}
			return nil
		})
		return out, err
	}, nil
}

func dictionary(language string) (split, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(cache, "gears", "need", "search", "lexical-all")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	if err := datapack.Install(dir, lexical.Manifest); err != nil {
		return nil, err
	}
	g, _, err := lexical.New(dir, gearkit.Config{Lazy: []string{"*"}})
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, text string) ([]string, error) {
		var out []string
		err := runs(text, func(run string, unspaced bool) error {
			if !unspaced {
				out = append(out, run)
				return nil
			}
			r, err := g.SegmentWords(ctx, &lexicalgen.SegmentRequest{Language: language, Values: []string{run}})
			if err != nil {
				return err
			}
			for _, w := range r.Results[0].Words {
				out = append(out, w.Text)
			}
			return nil
		})
		return out, err
	}, nil
}

func both(a, b func(string) (split, error), language string) (split, error) {
	first, err := a(language)
	if err != nil {
		return nil, err
	}
	second, err := b(language)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, text string) ([]string, error) {
		x, err := first(ctx, text)
		if err != nil {
			return nil, err
		}
		y, err := second(ctx, text)
		return append(x, y...), err
	}, nil
}

// memory ranks by BM25 as the Gear does (k1 1.2, b 0.75), on words cut in one way.
func memory(cut func(language string) (split, error)) loader {
	return func(ctx context.Context, _ *search.Gear, _ dbtest.DB, language string, docs []text) (candidate, error) {
		words, err := cut(language)
		if err != nil {
			return nil, err
		}
		type entry struct {
			doc int32
			tf  float32
		}
		index := map[string][]entry{}
		lens := make([]float64, len(docs))
		total := 0.0
		for i, d := range docs {
			ws, err := words(ctx, d.Title+"\n"+d.Text)
			if err != nil {
				return nil, err
			}
			lens[i] = float64(len(ws))
			total += lens[i]
			tf := map[string]float32{}
			for _, w := range ws {
				tf[w]++
			}
			for w, n := range tf {
				if _, ok := index[w]; !ok {
					w = strings.Clone(w)
				}
				index[w] = append(index[w], entry{int32(i), n})
			}
		}
		mean := total / float64(len(docs))
		return func(ctx context.Context, query string) ([]string, error) {
			ws, err := words(ctx, query)
			if err != nil {
				return nil, err
			}
			slices.Sort(ws)
			scores := map[int32]float64{}
			for _, w := range slices.Compact(ws) {
				df := float64(len(index[w]))
				idf := math.Log(1 + (float64(len(docs))-df+0.5)/(df+0.5))
				for _, e := range index[w] {
					tf := float64(e.tf)
					scores[e.doc] += idf * tf * 2.2 / (tf + 1.2*(0.25+0.75*lens[e.doc]/mean))
				}
			}
			found := make([]int32, 0, len(scores))
			for d := range scores {
				found = append(found, d)
			}
			slices.SortFunc(found, func(a, b int32) int {
				if scores[a] != scores[b] {
					return int(math.Copysign(1, scores[b]-scores[a]))
				}
				return int(a - b)
			})
			var keys []string
			for _, d := range found[:min(len(found), 100)] {
				keys = append(keys, docs[d].ID)
			}
			return keys, nil
		}, nil
	}
}
