package main

import "fmt"

// documents are the operations that change an index: each case makes its own and says what the next answer is.
func documents(s *suite) {
	settings := func(extra object) object {
		out := object{
			"languages": []string{"en"}, "text_fields": []string{"text"}, "filter_fields": []object{{"name": "reader", "type": "keyword", "facet": false}},
			"vector": object{"model": "a", "dimensions": 2, "distance": "l2", "precision": "half"},
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	create := func(index string) object {
		return step("createIndex", object{"index": index, "settings": settings(nil)})
	}
	doc := func(key, text string, refs ...string) object {
		out := object{"key": key, "texts": []object{{"field": "text", "text": text}}}
		if refs != nil {
			out["references"] = refs
		}
		return out
	}
	withVector := func(d object, model string, v ...float64) object {
		d["vector"] = object{"model": model, "values": v}
		return d
	}
	put := func(index string, docs ...object) object {
		return step("putDocuments", object{"index": index, "documents": docs})
	}
	index := func(name string, documents, vectors int, extra object) object {
		return object{"index": name, "settings": settings(extra), "documents": documents, "documents_with_vector": vectors, "outdated": false}
	}
	three := func(name string) object {
		return put(name, withVector(doc("k1", "one fox", "file-1"), "a", 1, 2), doc("k2", "two foxes", "file-1", "person-9"), withVector(doc("k3", "three owls", "person-9"), "a", 3, 4))
	}
	nothing := all().request
	fox := func(name string) object {
		return object{"index": name, "query": object{"text": "fox"}, "filter": nothing}
	}

	s.expect("createIndex", "a new index, with the defaults filled in", "", nil, object{"index": "new", "settings": object{
		"languages": []string{"zh-Hans", "en"}, "text_fields": []string{"title", "body"}, "filter_fields": []object{{"name": "dept", "type": "keyword"}}, "vector": object{"model": "m", "dimensions": 3072, "distance": "cosine"},
	}}, object{"index": "new", "documents": 0, "documents_with_vector": 0, "outdated": false, "settings": object{
		"languages": []string{"zh-Hans", "en"}, "text_fields": []string{"title", "body"}, "filter_fields": []object{{"name": "dept", "type": "keyword", "facet": false}},
		"vector": object{"model": "m", "dimensions": 3072, "distance": "cosine", "precision": "half"},
	}})
	s.expect("createIndex", "the same again", "", []object{create("twice"), three("twice")}, object{"index": "twice", "settings": settings(nil)}, index("twice", 3, 2, nil))
	s.expect("createIndex", "more dimensions than a graph takes", "", nil, object{"index": "wide", "settings": object{
		"languages": []string{"en"}, "text_fields": []string{"text"}, "vector": object{"model": "m", "dimensions": 16000, "distance": "inner_product", "precision": "full"},
	}}, object{"index": "wide", "documents": 0, "documents_with_vector": 0, "outdated": false, "settings": object{
		"languages": []string{"en"}, "text_fields": []string{"text"}, "filter_fields": []object{}, "vector": object{"model": "m", "dimensions": 16000, "distance": "inner_product", "precision": "full"},
	}})

	s.expect("listIndexes", "some of them, by name", "", []object{create("list-b"), create("list-a"), three("list-b")}, object{"indexes": []string{"list-b", "list-none", "list-a"}},
		object{"indexes": []object{index("list-a", 0, 0, nil), index("list-b", 3, 2, nil)}})

	s.expect("dropIndex", "an index", "", []object{create("gone"), three("gone")}, object{"index": "gone"}, object{"dropped": true})
	s.expect("dropIndex", "no index", "", nil, object{"index": "never"}, object{"dropped": false})
	s.expect("dropIndex", "an index being rebuilt", "", []object{create("gone-both"), three("gone-both"), step("startRebuild", object{"index": "gone-both"})}, object{"index": "gone-both"}, object{"dropped": true})

	s.expect("putDocuments", "new ones", "", []object{create("put")}, three("put")["request"].(object), object{"created": 3, "replaced": 0, "unchanged": 0})
	s.expect("putDocuments", "one new, one the same, one replaced", "", []object{create("put-again"), three("put-again")}, put("put-again",
		withVector(doc("k1", "one fox", "file-1"), "a", 1, 2), doc("k2", "two wolves"), doc("k4", "four"))["request"].(object), object{"created": 1, "replaced": 1, "unchanged": 1})
	s.expect("putDocuments", "another vector replaces, none at all does not", "", []object{create("put-vector"), three("put-vector")}, put("put-vector",
		withVector(doc("k1", "one fox", "file-1"), "a", 1, 3), doc("k3", "three owls", "person-9"))["request"].(object), object{"created": 0, "replaced": 1, "unchanged": 1})
	s.expect("searchText", "a replaced document is found by what it says now only", "", []object{create("put-text"), three("put-text"), put("put-text", doc("k1", "one wolf"))},
		fox("put-text"), foxAlone("k2", 2, 6, 1, 3))
	s.expect("searchVectors", "a document with other words loses its vector, one with the same keeps it", "", []object{create("put-lost"), three("put-lost"), put("put-lost", doc("k1", "one wolf"), doc("k3", "three owls"))},
		object{"index": "put-lost", "vector": object{"model": "a", "values": []float64{3, 4}}, "filter": nothing}, object{"exact": true, "hits": []object{{"key": "k3", "distance": 0}}})

	s.expect("putVectors", "for documents that are there", "", []object{create("vec"), three("vec")}, object{"index": "vec", "model": "a", "vectors": []object{{"key": "k2", "values": []float64{0, 1}}, {"key": "k9", "values": []float64{0, 1}}}},
		object{"set": 1, "unknown": []string{"k9"}})

	s.expect("deleteDocuments", "by key and by reference", "", []object{create("del"), three("del")}, object{"index": "del", "keys": []string{"k1", "k7"}, "references": []string{"person-9", "nobody"}}, object{"deleted": 3})
	s.expect("deleteDocuments", "by reference", "", []object{create("del-ref"), three("del-ref")}, object{"index": "del-ref", "references": []string{"file-1"}}, object{"deleted": 2})
	s.expect("deleteDocuments", "nothing there", "", []object{create("del-none"), three("del-none")}, object{"index": "del-none", "keys": []string{"K1"}}, object{"deleted": 0})
	s.expect("searchText", "a deleted document is gone", "", []object{create("del-text"), three("del-text"), step("deleteDocuments", object{"index": "del-text", "keys": []string{"k1"}})}, fox("del-text"), foxAlone("k2", 2, 4, 1, 2))

	s.expect("listDocuments", "a page", "", []object{create("ls"), three("ls")}, object{"index": "ls", "limit": 2}, object{"documents": []object{{"key": "k1"}, {"key": "k2"}}, "next": "k2"})
	s.expect("listDocuments", "the last page", "", []object{create("ls-last"), three("ls-last")}, object{"index": "ls-last", "limit": 2, "after": "k2"}, object{"documents": []object{{"key": "k3"}}})
	s.expect("listDocuments", "without a vector", "", []object{create("ls-bare"), three("ls-bare")}, object{"index": "ls-bare", "missing_vector": true}, object{"documents": []object{{"key": "k2"}}})

	other := object{"vector": object{"model": "b", "dimensions": 3, "distance": "cosine", "precision": "full"}}
	start := func(name string, extra object) object {
		return step("startRebuild", object{"index": name, "settings": settings(extra)})
	}
	advance := func(name string) object { return step("advanceRebuild", object{"index": name}) }
	rebuilt := func(i object, documents, vectors, remaining int, extra object) object {
		i["rebuild"] = object{"settings": settings(extra), "documents": documents, "documents_with_vector": vectors, "remaining": remaining}
		return i
	}
	s.expect("startRebuild", "with another model", "", []object{create("re"), three("re")}, start("re", other)["request"].(object), rebuilt(index("re", 3, 2, nil), 0, 0, 3, other))
	s.expect("startRebuild", "with the same settings", "", []object{create("re-same"), three("re-same")}, object{"index": "re-same"}, rebuilt(index("re-same", 3, 2, nil), 0, 0, 3, nil))
	s.expect("advanceRebuild", "some documents", "", []object{create("adv"), three("adv"), start("adv", other)}, object{"index": "adv", "documents": 2}, object{"copied": 2, "remaining": 1})
	s.expect("advanceRebuild", "what was put meanwhile is in both already", "", []object{create("adv-put"), three("adv-put"), start("adv-put", nil), put("adv-put", doc("k2", "two again"), doc("k4", "four"))}, object{"index": "adv-put"},
		object{"copied": 2, "remaining": 0})
	s.expect("listIndexes", "a rebuild copies vectors of the same model", "", []object{create("adv-vec"), three("adv-vec"), start("adv-vec", object{"languages": []string{"de"}}), advance("adv-vec")}, object{"indexes": []string{"adv-vec"}},
		object{"indexes": []object{rebuilt(index("adv-vec", 3, 2, nil), 3, 2, 0, object{"languages": []string{"de"}})}})
	s.expect("listDocuments", "those of a rebuild that still need a vector", "", []object{create("need"), three("need"), start("need", other), advance("need")}, object{"index": "need", "rebuild": true, "missing_vector": true, "limit": 2},
		object{"documents": []object{{"key": "k1"}, {"key": "k2"}}, "next": "k2"})
	newVectors := func(name string) object {
		return step("putVectors", object{"index": name, "model": "b", "vectors": []object{{"key": "k1", "values": []float64{1, 0, 0}}, {"key": "k3", "values": []float64{0, 1, 0}}}})
	}
	s.expect("switchIndex", "to another model", "", []object{create("sw"), three("sw"), start("sw", other), advance("sw"), newVectors("sw")}, object{"index": "sw"}, index("sw", 3, 2, other))
	s.expect("switchIndex", "without the new vectors, knowing it", "", []object{create("sw-bare"), three("sw-bare"), start("sw-bare", other), advance("sw-bare")}, object{"index": "sw-bare", "accept_missing_vectors": true}, index("sw-bare", 3, 0, other))
	s.expect("searchVectors", "the old model answers until the switch", "", []object{create("sw-old"), three("sw-old"), start("sw-old", other), advance("sw-old"), newVectors("sw-old")},
		object{"index": "sw-old", "vector": object{"model": "a", "values": []float64{1, 2}}, "filter": nothing, "limit": 1}, object{"exact": true, "hits": []object{{"key": "k1", "distance": 0}}})
	s.expect("searchVectors", "the new model answers after the switch", "", []object{create("sw-new"), three("sw-new"), start("sw-new", other), advance("sw-new"), newVectors("sw-new"), step("switchIndex", object{"index": "sw-new"})},
		object{"index": "sw-new", "vector": object{"model": "b", "values": []float64{1, 0, 0}}, "filter": nothing}, object{"exact": true, "hits": []object{{"key": "k1", "distance": 0}, {"key": "k3", "distance": 1}}})
	s.expect("cancelRebuild", "the index stays as it was", "", []object{create("cancel"), three("cancel"), start("cancel", other), advance("cancel")}, object{"index": "cancel"}, index("cancel", 3, 2, nil))
}

// foxAlone is the answer when fox is in one document alone: it has so many words, all have so many together, and the
// word is in so many of the documents.
func foxAlone(key string, words, total, with, documents int) object {
	var docs []*document
	filler := func(k string, n, foxes int) *document {
		var p []piece
		for i := range n {
			t := fmt.Sprintf("w%d", i)
			if i < foxes {
				t = "fox"
			}
			p = append(p, piece{t, t})
		}
		return &document{key: k, fields: []field{compose("text", p)}}
	}
	docs = append(docs, filler(key, words, with))
	for i := 1; i < documents; i++ {
		docs = append(docs, filler(fmt.Sprintf("other-%d", i), (total-words)/(documents-1), 0))
	}
	q := &search{words: []asked{{terms: []string{"fox"}}}, fields: []string{"text"}, condition: all(), limit: 10}
	return q.respond(docs)
}
