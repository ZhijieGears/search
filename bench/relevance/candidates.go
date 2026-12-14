package main

import (
	"context"
	"slices"

	"github.com/ZhijieGears/gearkit/go/database/dbtest"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/gen"
)

var candidates = []struct {
	name string
	load func(ctx context.Context, g *search.Gear, db dbtest.DB, language string, docs []text) (candidate, error)
}{
	{"自己写", own},
}

func everything() gen.Filter { return gen.Filter{All: []gen.Filter{}} }

func own(ctx context.Context, g *search.Gear, _ dbtest.DB, language string, docs []text) (candidate, error) {
	_, err := g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: "judged", Settings: gen.Settings{
		Languages: []gen.Language{gen.Language(language)}, TextFields: []gen.Name{"title", "text"},
	}})
	if err != nil {
		return nil, err
	}
	for some := range slices.Chunk(docs, 1000) {
		req := &gen.PutDocumentsRequest{Index: "judged"}
		for _, d := range some {
			req.Documents = append(req.Documents, gen.Document{Key: gen.Key(d.ID), Texts: []gen.FieldText{{Field: "title", Text: d.Title}, {Field: "text", Text: d.Text}}})
		}
		if _, err := g.PutDocuments(ctx, req); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, query string) ([]string, error) {
		r, err := g.SearchText(ctx, &gen.SearchTextRequest{Index: "judged", Query: gen.TextQuery{Text: query}, Filter: everything(), Limit: gen.NewOptInt(100)})
		if err != nil {
			return nil, err
		}
		keys := make([]string, len(r.Hits))
		for i, h := range r.Hits {
			keys[i] = string(h.Key)
		}
		return keys, nil
	}, nil
}
