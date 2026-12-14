package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// offer is a completion with every way to begin typing it, already in lower case, without accents and simplified.
type offer struct {
	text    string
	weight  int
	aliases []string
	starts  []string
}

func completions(s *suite) {
	offers := []offer{
		{"New York", 50, nil, []string{"new york", "york"}},
		{"new yorker", 20, nil, []string{"new yorker", "yorker"}},
		{"Newark", 50, nil, []string{"newark"}},
		{"Österreich", 30, nil, []string{"osterreich"}},
		{"Oslo", 30, nil, []string{"oslo"}},
		{"São Paulo", 40, nil, []string{"sao paulo", "paulo"}},
		{"Москва", 45, nil, []string{"москва"}},
		{"東京タワー", 35, []string{"とうきょうたわー", "tokyo tower"}, nil},
		{"中国银行", 60, nil, nil},
		{"中國銀行", 10, nil, nil},
		{"重庆", 55, nil, nil},
		{"绿地", 5, nil, nil},
		{"100% Wool", 1, nil, []string{"100% wool", "wool"}},
	}
	// The pinyin of the Chinese ones, by CC-CEDICT (https://cc-cedict.org): Zhong1 guo2 Yin2 hang2, Chong2 qing4, lu:4 di4, dong1 jing1.
	sounds := map[string][]string{"中国银行": {"zhong", "guo", "yin", "hang"}, "重庆": {"chong", "qing"}, "绿地": {"lv", "di"}}
	for i := range offers {
		o := &offers[i]
		simple := o.text
		if simple == "中國銀行" {
			simple = "中国银行"
		}
		r := []rune(simple)
		if p := sounds[simple]; p != nil {
			for k := range r {
				initials := ""
				for _, x := range p[k:] {
					initials += x[:1]
				}
				o.starts = append(o.starts, string(r[k:]), strings.Join(p[k:], ""), initials)
			}
		}
		if o.text == "東京タワー" {
			o.starts = []string{"东京タワー", "京タワー", "タワー", "ワー", "ー", "とうきょうたわー", "tokyo tower", "tower"}
		}
	}
	docs := make([]*document, 8)
	carried := make([][]offer, len(docs))
	for i := range docs {
		docs[i] = &document{key: fmt.Sprintf("c%d", i), attributes: map[string][]string{"reader": {[]string{"anna", "bo"}[i%2]}}}
	}
	for i, o := range offers {
		carried[i%len(docs)] = append(carried[i%len(docs)], o)
	}
	again := offers[0]
	again.weight = 70
	carried[1] = append(carried[1], again)
	var list []object
	for i, d := range docs {
		r := d.request([]string{"reader"}, "")
		var cs []object
		for _, o := range carried[i] {
			c := object{"text": o.text, "weight": o.weight}
			if o.aliases != nil {
				c["aliases"] = o.aliases
			}
			cs = append(cs, c)
		}
		r["completions"] = cs
		list = append(list, r)
	}
	s.fixtures["completions"] = []object{
		step("createIndex", object{"index": "completions", "settings": object{"languages": []string{"en", "zh"}, "text_fields": []string{"text"}, "filter_fields": []object{{"name": "reader", "type": "keyword"}}}}),
		step("putDocuments", object{"index": "completions", "documents": list}),
	}
	add := func(note, typed string, begins []string, c condition, limit int) {
		best := map[string]int{}
		for i, d := range docs {
			if !c.holds(d) {
				continue
			}
			for _, o := range carried[i] {
				if slices.ContainsFunc(o.starts, func(s string) bool {
					return slices.ContainsFunc(begins, func(b string) bool { return strings.HasPrefix(s, b) })
				}) {
					if w, ok := best[o.text]; !ok || o.weight > w {
						best[o.text] = o.weight
					}
				}
			}
		}
		texts := []string{}
		for t := range best {
			texts = append(texts, t)
		}
		slices.SortFunc(texts, func(a, b string) int { return cmp.Or(cmp.Compare(best[b], best[a]), cmp.Compare(a, b)) })
		out := []object{}
		for _, t := range texts[:min(len(texts), limit)] {
			out = append(out, object{"text": t, "weight": best[t]})
		}
		r := object{"index": "completions", "text": typed, "filter": c.request}
		if limit != 10 {
			r["limit"] = limit
		}
		s.expect("complete", note, "completions", nil, r, object{"completions": out})
	}
	for _, x := range []struct{ note, typed, begins string }{
		{"the first word", "new", "new"},
		{"a later word", "yor", "yor"},
		{"two words", "New  Yo", "new yo"},
		{"accents typed or not", "Ös", "os"},
		{"another script", "МОС", "мос"},
		{"an alias", "tok", "tok"},
		{"an alias in kana", "とうきょう", "とうきょう"},
		{"Chinese characters", "中国", "中国"},
		{"traditional characters", "銀", "银"},
		{"pinyin", "zhongg", "zhongg"},
		{"pinyin of a later character", "yinh", "yinh"},
		{"initials", "zgy", "zgy"},
		{"a reading the phrase decides", "chongq", "chongq"},
		{"ü typed as v", "lvd", "lvd"},
		{"signs that mean something in LIKE", "100%", "100%"},
		{"nothing", "qqq", "qqq"},
	} {
		add(x.note, x.typed, []string{x.begins}, all(), 10)
	}
	add("characters and pinyin together", "中guo", []string{"zhongguo"}, all(), 10)
	add("pinyin with spaces", "zhong guo", []string{"zhongguo"}, all(), 10)
	add("under a filter", "n", []string{"n"}, in("reader", "anna"), 10)
	add("under another filter", "n", []string{"n"}, in("reader", "bo"), 10)
	add("nothing let through", "n", []string{"n"}, either(), 10)
	add("the first two", "n", []string{"n"}, all(), 2)
}
