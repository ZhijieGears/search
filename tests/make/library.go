package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Words and their stems from the sample vocabulary of https://snowballstem.org/algorithms/english/stemmer.html.
var stems = [][2]string{
	{"consign", "consign"}, {"consigned", "consign"}, {"consigning", "consign"}, {"consignment", "consign"}, {"consist", "consist"}, {"consisted", "consist"},
	{"consistency", "consist"}, {"consistent", "consist"}, {"consistently", "consist"}, {"consisting", "consist"}, {"consists", "consist"},
	{"consolation", "consol"}, {"consolations", "consol"}, {"consolatory", "consolatori"}, {"console", "consol"}, {"consoled", "consol"},
	{"conspicuous", "conspicu"}, {"conspicuously", "conspicu"}, {"conspiracy", "conspiraci"}, {"conspirator", "conspir"}, {"conspired", "conspir"}, {"conspiring", "conspir"},
	{"constable", "constabl"}, {"constables", "constabl"}, {"constance", "constanc"}, {"constancy", "constanc"}, {"constant", "constant"},
	{"knack", "knack"}, {"knave", "knave"}, {"knaves", "knave"}, {"knavish", "knavish"}, {"kneaded", "knead"}, {"kneading", "knead"}, {"knee", "knee"},
	{"kneel", "kneel"}, {"kneeled", "kneel"}, {"kneeling", "kneel"}, {"kneels", "kneel"}, {"knees", "knee"}, {"knell", "knell"}, {"knew", "knew"}, {"knick", "knick"},
	{"knif", "knif"}, {"knife", "knife"}, {"knight", "knight"}, {"knightly", "knight"}, {"knights", "knight"}, {"knit", "knit"}, {"knits", "knit"}, {"knitted", "knit"},
	{"knitting", "knit"}, {"knives", "knive"}, {"knob", "knob"}, {"knobs", "knob"}, {"knock", "knock"}, {"knocked", "knock"}, {"knocker", "knocker"}, {"knocking", "knock"},
}

func stemOf(word string) string {
	for _, s := range stems {
		if s[0] == word {
			return s[1]
		}
	}
	panic("no stem for " + word)
}

func sentence(d *dice, words int) []piece {
	var out []piece
	for i := range words {
		if i > 0 {
			out = append(out, piece{text: pick(d, []string{" ", " ", " ", ", ", ". ", "\n", " – "})})
		}
		w := pick(d, stems[:])
		surface := w[0]
		switch d.roll(6) {
		case 0:
			surface = strings.ToUpper(surface)
		case 1:
			surface = strings.ToUpper(surface[:1]) + surface[1:]
		}
		out = append(out, piece{surface, w[1]})
	}
	return out
}

var libraryFields = []string{"shelf", "reader", "price", "added"}

func number(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return f
}

// The dates of the library are all written alike, so their order is that of their digits.
func moment(s string) float64 {
	return number(strings.NewReplacer("-", "", "T", "", ":", "", "Z", "").Replace(s))
}

func makeLibrary() []*document {
	d := dice(20261214)
	var docs []*document
	for i := range 80 {
		doc := &document{key: fmt.Sprintf("book-%02d", (i*37)%80), attributes: map[string][]string{}, references: []string{fmt.Sprintf("crate-%d", i%9)}}
		if d.roll(8) > 0 {
			doc.fields = append(doc.fields, compose("title", sentence(&d, 1+d.roll(4))))
		}
		if d.roll(12) > 0 {
			doc.fields = append(doc.fields, compose("body", sentence(&d, 3+d.roll(30))))
		}
		if d.roll(10) > 0 {
			doc.attributes["shelf"] = some(&d, []string{"a", "b", "c", "d:e", "f f"}, 1+d.roll(3))
		}
		doc.attributes["reader"] = some(&d, []string{"anna", "bo", "chen", "dana", "eli", "fay"}, 1+d.roll(2))
		if d.roll(4) > 0 {
			doc.attributes["price"] = []string{pick(&d, []string{"0", "-3", "9.99", "10", "10.50", "25", "100.001"})}
		}
		if d.roll(3) > 0 {
			doc.attributes["added"] = []string{fmt.Sprintf("2026-%02d-%02dT%02d:00:00Z", 1+d.roll(12), 1+d.roll(28), d.roll(24))}
		}
		docs = append(docs, doc)
	}
	return docs
}

func put(index string, docs []*document, order []string, model string) object {
	var list []object
	for _, d := range docs {
		list = append(list, d.request(order, model))
	}
	return step("putDocuments", object{"index": index, "documents": list})
}

func library(s *suite) {
	docs := makeLibrary()
	s.fixtures["library"] = []object{
		step("createIndex", object{"index": "library", "settings": object{
			"languages": []string{"en"}, "text_fields": []string{"title", "body"},
			"filter_fields": []object{{"name": "shelf", "type": "keyword", "facet": true}, {"name": "reader", "type": "keyword"}, {"name": "price", "type": "number"}, {"name": "added", "type": "time"}},
		}}),
		put("library", docs, libraryFields, ""),
	}
	everyone := all()
	fields := []string{"title", "body"}
	add := func(note string, query object, q search) {
		q.attributesOrder = libraryFields
		r := object{"index": "library", "query": query}
		if q.fields == nil {
			q.fields = fields
		} else {
			var list []object
			for _, f := range q.fields {
				o := object{"field": f}
				if w, ok := q.weights[f]; ok {
					o["weight"] = w
				}
				list = append(list, o)
			}
			query["fields"] = list
		}
		if q.condition.holds == nil {
			q.condition = everyone
		}
		r["filter"] = q.condition.request
		if q.limit == 0 {
			q.limit = 10
		} else {
			r["limit"] = max(q.limit, 0)
			q.limit = max(q.limit, 0)
		}
		if q.offset > 0 {
			r["offset"] = q.offset
		}
		if q.mark {
			r["highlight"] = object{"length": 10000}
		}
		if q.facets != nil {
			var list []object
			for _, f := range q.facets {
				list = append(list, object{"field": f, "limit": q.facetLimit})
			}
			r["facets"] = list
		}
		if q.includeFields != nil {
			r["include"] = q.includeFields
		}
		s.expect("searchText", note, "library", nil, r, q.respond(docs))
	}
	words := func(list ...string) []asked {
		var out []asked
		for _, w := range list {
			if a := (asked{terms: []string{stemOf(w)}}); !slices.ContainsFunc(out, func(o asked) bool { return o.terms[0] == a.terms[0] }) {
				out = append(out, a)
			}
		}
		return out
	}
	add("one word, found by its stem", object{"text": "Knitting"}, search{words: words("knitting"), mark: true})
	add("several words, any of them", object{"text": "knights kneeling, constantly? no: constant"}, search{
		words: append(words("knights", "kneeling"), asked{terms: []string{"constant"}}, asked{terms: []string{"no"}}), mark: true,
	})
	add("a word twice counts once", object{"text": "knob KNOBS knob"}, search{words: words("knob")})
	add("a word no document has", object{"text": "zebra"}, search{words: []asked{{terms: []string{"zebra"}}}})
	add("no word at all", object{"text": " – ?! "}, search{})
	add("every word", object{"text": "knives console", "match": "all"}, search{words: words("knives", "console"), every: true, mark: true})
	add("every word, one of them nowhere", object{"text": "knives zebra", "match": "all"}, search{words: append(words("knives"), asked{terms: []string{"zebra"}}), every: true})
	for k, d := range docs[:6] {
		if len(d.fields) == 0 || len(d.fields[len(d.fields)-1].terms) < 3 {
			continue
		}
		f := d.fields[len(d.fields)-1]
		r := []rune(f.text)
		phrase := string(r[f.terms[0].start:f.terms[1].end])
		run := []string{f.terms[0].name, f.terms[1].name}
		var ask []asked
		for _, t := range run {
			if !slices.ContainsFunc(ask, func(a asked) bool { return a.terms[0] == t }) {
				ask = append(ask, asked{terms: []string{t}, phraseOnly: true})
			}
		}
		add(fmt.Sprintf("phrase %d", k+1), object{"text": "", "phrases": []string{phrase}}, search{words: ask, phrases: [][]string{run}, mark: true})
		knock := words("knock")
		if !slices.Contains(run, "knock") {
			add(fmt.Sprintf("phrase %d beside a word", k+1), object{"text": "knock", "phrases": []string{phrase}}, search{words: append(knock, ask...), phrases: [][]string{run}})
		}
		add(fmt.Sprintf("phrase %d left out", k+1), object{"text": "knock knight", "exclude": []string{phrase}}, search{words: words("knock", "knight"), exclude: [][]string{run}})
	}
	add("words left out", object{"text": "knock knight", "exclude": []string{"consoled", "knee"}}, search{words: words("knock", "knight"), exclude: [][]string{{"consol"}, {"knee"}}})
	add("the beginning of a word", object{"text": "constable kni", "prefix": true}, search{words: append(words("constable"), asked{terms: []string{"kni"}, prefixes: []string{"kni"}}), mark: true})
	add("the beginning of a word that its stem is shorter than", object{"text": "conspirin", "prefix": true}, search{
		words: []asked{{terms: []string{"conspirin"}, prefixes: []string{"conspirin"}, others: []string{"conspiri", "conspir", "conspi"}}}, mark: true,
	})
	add("a letter wrong", object{"text": "knoght", "typos": true}, search{words: []asked{{terms: []string{"knoght"}, others: []string{"knight"}}}, mark: true})
	add("a letter missing", object{"text": "constble", "typos": true}, search{words: []asked{{terms: []string{"constbl"}, others: []string{"constabl"}}}})
	add("a letter too many, beside a word that is right", object{"text": "consoole knife", "typos": true}, search{words: append([]asked{{terms: []string{"consool"}, others: []string{"consol"}}}, words("knife")...)})
	add("two letters swapped", object{"text": "nkave", "typos": true}, search{words: []asked{{terms: []string{"nkave"}, others: []string{"knave"}}}})
	add("typos leave a word alone that is there", object{"text": "knell", "typos": true}, search{words: words("knell")})
	add("a letter wrong without typos", object{"text": "knoght"}, search{words: []asked{{terms: []string{"knoght"}}}})
	add("one field", object{"text": "knight consist"}, search{words: words("knight", "consist"), fields: []string{"title"}, mark: true})
	add("fields by weight", object{"text": "knight consist"}, search{words: words("knight", "consist"), fields: []string{"body", "title"}, weights: map[string]float64{"title": 4.5, "body": 0.5}, mark: true})

	plain := object{"text": "knock consist kneel"}
	query := func() object { return object{"text": plain["text"]} }
	three := words("knock", "consist", "kneel")
	many := []string{}
	for i := range 100 {
		many = append(many, fmt.Sprintf("nobody-%d", i))
	}
	for _, f := range []struct {
		note string
		c    condition
	}{
		{"nothing let through", either()},
		{"a field with no value allowed", in("reader")},
		{"one value", in("reader", "bo")},
		{"one of several values", in("reader", "bo", "eli", "nobody")},
		{"more values than are compared one by one", in("reader", append([]string{"bo", "eli"}, many...)...)},
		{"many values none of which is there", in("reader", many...)},
		{"values with the separator of the tags", in("shelf", "d:e", "f f")},
		{"a value that is the beginning of another", in("shelf", "d", "f")},
		{"all of several conditions", all(in("reader", "bo", "chen"), in("shelf", "a"))},
		{"any of several conditions", either(in("reader", "bo"), in("shelf", "a", "b"))},
		{"conditions in each other", either(all(in("reader", "dana"), not(in("shelf", "c"))), all(in("reader", "fay"), either(in("shelf", "a"), in("shelf", "b"))))},
		{"not", not(in("shelf", "a", "b"))},
		{"has a value", exists("shelf", true)},
		{"has no value", exists("shelf", false)},
		{"numbers from", between("price", "10.0", "", number)},
		{"numbers to, which is left out", between("price", "", "10", number)},
		{"numbers in a range", between("price", "-3", "25.000", number)},
		{"not in a range of numbers, or without one", not(between("price", "0", "50", number))},
		{"has no number", exists("price", false)},
		{"a range of time", between("added", "2026-03-01T00:00:00Z", "2026-09-01T00:00:00Z", moment)},
		{"has a time", exists("added", true)},
	} {
		add("filter: "+f.note, query(), search{words: three, condition: f.c, facets: []string{"shelf"}, facetLimit: 10})
	}
	add("filter: numbers one of", query(), search{words: three, condition: condition{object{"field": "price", "in": []string{"10.00", "25"}}, func(d *document) bool {
		return slices.ContainsFunc(d.attributes["price"], func(v string) bool { return number(v) == 10 || number(v) == 25 })
	}}})
	add("filter: a typo is looked for among the documents let through", object{"text": "knick", "typos": true}, search{
		words:     []asked{{terms: []string{"knick"}, others: []string{"knack", "knock"}}},
		condition: not(either(in("reader", "anna"), in("reader", "bo"), in("reader", "chen"), in("reader", "dana"))), mark: true,
	})
	add("page 2", query(), search{words: three, offset: 10, limit: 10})
	add("a page across the end", query(), search{words: three, offset: 50, limit: 100})
	add("a page beyond the end", query(), search{words: three, offset: 500})
	add("only the total and the facets", query(), search{words: three, limit: -1, facets: []string{"shelf"}, facetLimit: 2})
	add("what the documents hold", query(), search{words: three, limit: 3, includeFields: []string{"texts", "attributes", "references"}})
	add("only the attributes", query(), search{words: three, limit: 3, includeFields: []string{"attributes"}})
}
