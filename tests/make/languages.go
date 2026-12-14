package main

import (
	"fmt"
	"strings"
)

// speech is a document whose words are written with the term they have, and queries that name the terms they ask for.
type speech struct {
	language string
	text     []piece
	queries  []ask
	why      string
}

type ask struct {
	text  string
	words []asked
}

func one(text string, terms ...string) ask {
	a := ask{text: text}
	for _, t := range terms {
		a.words = append(a.words, asked{terms: []string{t}})
	}
	return a
}

func spokenText(words ...string) []piece {
	var out []piece
	for i, w := range words {
		if i > 0 {
			out = append(out, piece{text: " "})
		}
		surface, name, _ := strings.Cut(w, "=")
		out = append(out, piece{surface, name})
	}
	return out
}

// languages puts one document per language into one index. The terms are names of the reference: it says which words
// are to be taken as one, for the reason given in why, and the Gear has to find them so.
func languages(s *suite) {
	speeches := []speech{
		{"de", spokenText("Häuser=haus", "gehören=x1", "Frau=x2", "Müller=muller"), []ask{one("haus", "haus"), one("MÜLLER", "muller"), one("Mueller", "muller"), one("Muller", "muller")}, "Snowball stem; ue for ü (DIN 5007-2)"},
		{"fr", []piece{{"l'", ""}, {"hôtel", "hotel"}, {" ", ""}, {"été", "ete"}}, []ask{one("hotel", "hotel"), one("L’HÔTEL", "hotel"), one("Été", "ete")}, "elision; accents; case"},
		{"es", spokenText("canciones=cancion", "niños=nino"), []ask{one("canción", "cancion"), one("nino", "nino")}, "Snowball stem; accents"},
		{"tr", spokenText("İSTANBUL=istanbul", "kitapları=kitap"), []ask{one("istanbul", "istanbul"), one("kitap", "kitap")}, "dotted I (Unicode SpecialCasing); Snowball stem"},
		{"ru", spokenText("кошками=кошк", "ёлка=елк"), []ask{one("кошка", "кошк"), one("елка", "елк")}, "Snowball stem; ё written as е"},
		{"el", spokenText("ΟΔΟΣ=odos", "Αθήνα=athina"), []ask{one("οδος", "odos"), one("αθηνα", "athina")}, "final sigma (Unicode CaseFolding); accents"},
		{"ar", spokenText("كِتَابٌ=kitab"), []ask{one("كتاب", "kitab")}, "vowel marks"},
		{"he", spokenText("שָׁלוֹם=shalom"), []ask{one("שלום", "shalom")}, "points"},
		{"hi", spokenText("हिन्दी=hindi", "भाषा=bhasha"), []ask{one("हिन्दी", "hindi")}, "vowel signs stay"},
		{"vi", spokenText("Hà=ha", "Nội=noi"), []ask{one("ha noi", "ha", "noi")}, "tone marks"},
		{"pl", spokenText("Łódź=lodz"), []ask{one("lodz", "lodz")}, "ł, which has no decomposition"},
		{"en", append(spokenText("ＡＢＣ１２３=abc123", "U.S.A=usa"), piece{". ", ""}, piece{"ﬁle", "file"}), []ask{one("abc123", "abc123"), one("USA", "usa"), one("file", "file")}, "compatibility forms (UAX #15, NFKC)"},
		{"en", []piece{{"read", "read"}, {"_", ""}, {"me", "me"}, {" ", ""}, {"docs", "doc"}, {".", ""}, {"example", "exampl"}, {" ", ""}, {"3.14", "3.14"}}, []ask{one("me", "me"), one("example", "exampl"), one("3.14", "3.14")}, "parts of names; numbers whole"},
	}
	var docs []*document
	var list []object
	var tags []string
	for i, sp := range speeches {
		d := &document{key: fmt.Sprintf("%02d-%s", i, sp.language), fields: []field{compose("text", sp.text)}}
		docs = append(docs, d)
		r := d.request(nil, "")
		r["language"] = sp.language
		list = append(list, r)
		if len(tags) == 0 || tags[len(tags)-1] != sp.language {
			tags = append(tags, sp.language)
		}
	}
	s.fixtures["languages"] = []object{
		step("createIndex", object{"index": "languages", "settings": object{"languages": tags, "text_fields": []string{"text"}}}),
		step("putDocuments", object{"index": "languages", "documents": list}),
	}
	for _, sp := range speeches {
		for _, a := range sp.queries {
			q := search{words: a.words, fields: []string{"text"}, condition: all(), limit: 10, mark: true}
			s.expect("searchText", sp.language+": "+a.text+" ("+sp.why+")", "languages", nil,
				object{"index": "languages", "query": object{"text": a.text}, "filter": all().request, "highlight": object{}}, q.respond(docs))
		}
	}
	unspaced(s)
}

// unspaced are the scripts whose words have no spaces between them.
func unspaced(s *suite) {
	simple := map[rune]rune{'國': '国', '銀': '银', '華': '华', '東': '东', '產': '产', '業': '业'}
	docs := []*document{
		{key: "zh-1", fields: []field{pairs("text", "中华人民共和国，中国人民银行。", nil)}},
		{key: "zh-2", fields: []field{pairs("text", "中華民國的銀行業", simple)}},
		{key: "zh-3", fields: []field{pairs("text", "我喜欢喝茶。绿茶 红茶", nil)}},
		{key: "zh-4", fields: []field{pairs("text", "茶叶产业", nil)}},
		{key: "ja-1", fields: []field{pairs("text", "東京都に住んでいます", nil)}},
		{key: "ko-1", fields: []field{pairs("text", "학교에서 공부한다", nil)}},
	}
	var list []object
	for _, d := range docs {
		r := d.request(nil, "")
		r["language"] = d.key[:2]
		list = append(list, r)
	}
	s.fixtures["unspaced"] = []object{
		step("createIndex", object{"index": "unspaced", "settings": object{"languages": []string{"zh", "ja", "ko"}, "text_fields": []string{"text"}}}),
		step("putDocuments", object{"index": "unspaced", "documents": list}),
	}
	add := func(note string, query object, q search) {
		q.fields, q.condition, q.limit, q.mark = []string{"text"}, all(), 10, true
		s.expect("searchText", note, "unspaced", nil, object{"index": "unspaced", "query": query, "filter": all().request, "highlight": object{}}, q.respond(docs))
	}
	pair := func(terms ...string) []asked {
		var out []asked
		for _, t := range terms {
			out = append(out, asked{terms: strings.Split(t, "|")})
		}
		return out
	}
	single := func(list ...string) [][]string {
		var out [][]string
		for _, c := range list {
			out = append(out, strings.Split(c, "|"))
		}
		return out
	}
	add("zh: one character", object{"text": "茶"}, search{words: []asked{{terms: []string{"茶"}, single: true}}, characters: single("茶")})
	add("zh: one character among others", object{"text": "和 银行"}, search{words: append([]asked{{terms: []string{"和"}, single: true}}, pair("银行")...), characters: single("和", "银", "行")})
	add("zh: part of a word", object{"text": "共和"}, search{words: pair("共和"), characters: single("共", "和")})
	add("zh: traditional finds simplified", object{"text": "銀行"}, search{words: pair("银行|銀行"), characters: single("银|銀", "行")})
	add("zh: simplified finds traditional", object{"text": "中华"}, search{words: pair("中华"), characters: single("中", "华")})
	add("zh: every pair", object{"text": "人民银行", "match": "all"}, search{words: pair("人民", "民银", "银行"), characters: single("人", "民", "银", "行"), every: true})
	add("zh: a phrase is the same run of characters", object{"text": "", "phrases": []string{"人民银行"}}, search{
		words: []asked{{terms: []string{"人民"}, phraseOnly: true}, {terms: []string{"民银"}, phraseOnly: true}, {terms: []string{"银行"}, phraseOnly: true}}, phrases: [][]string{{"人民", "民银", "银行"}},
	})
	add("ko: a word without its particle", object{"text": "학교"}, search{words: pair("학교"), characters: single("학", "교")})
	add("ja: part of a word", object{"text": "東京"}, search{words: pair("東京|东京"), characters: single("東|东", "京")})
}
