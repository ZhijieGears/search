package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/ZhijieGears/gearkit/go/database/dbtest"
	"github.com/blevesearch/bleve/v2"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/cjk"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/de"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/en"
	_ "github.com/blevesearch/bleve/v2/analysis/lang/fi"
	"github.com/jackc/pgx/v5"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/gen"
)

type loader func(ctx context.Context, g *search.Gear, db dbtest.DB, language string, docs []text) (candidate, error)

// The names are those of candidates.yaml; what stands in brackets is how the candidate was set up.
var candidates = []struct {
	name string
	load loader
}{
	{"自己写", own},
	{"PostgreSQL 全文检索（自带的配置，ts_rank）", tsRank(false)},
	{"PostgreSQL 全文检索（自己写的词，ts_rank）", tsRank(true)},
	{"bleve（它的语言分析器，BM25）", bleveIndex},
	{"内存里的 BM25：成对的字", memory(pairsOf)},
	{"内存里的 BM25：词典分词（jieba、MeCab）", memory(dictionary)},
	{"内存里的 BM25：词典分词加成对的字", memory(func(l string) (split, error) { return both(dictionary, pairsOf, l) })},
}

func create(ctx context.Context, g *search.Gear, index gen.Name, language string) error {
	_, err := g.CreateIndex(ctx, &gen.CreateIndexRequest{Index: index, Settings: gen.Settings{
		Languages: []gen.Language{gen.Language(language)}, TextFields: []gen.Name{"title", "text"},
	}})
	return err
}

func own(ctx context.Context, g *search.Gear, _ dbtest.DB, language string, docs []text) (candidate, error) {
	if err := create(ctx, g, "judged", language); err != nil {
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
		r, err := g.SearchText(ctx, &gen.SearchTextRequest{Index: "judged", Query: gen.TextQuery{Text: query}, Filter: gen.Filter{All: []gen.Filter{}}, Limit: gen.NewOptInt(100)})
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

var configurations = map[string]string{"en": "english", "de": "german", "fi": "finnish"}

// tsRank ranks with what PostgreSQL has: the words joined by or, ts_rank divided by 1 + the logarithm of the length
// (PostgreSQL 18, section 12.3.3). With ours the texts are the terms the Gear made, so only the ranking differs.
func tsRank(ours bool) loader {
	return func(ctx context.Context, g *search.Gear, db dbtest.DB, language string, docs []text) (candidate, error) {
		conn, err := pgx.Connect(ctx, db.OwnerURL)
		if err != nil {
			return nil, err
		}
		config := "simple"
		if c, ok := configurations[language]; ok && !ours {
			config = c
		}
		table := fmt.Sprintf("ranked_%t", ours)
		if _, err := conn.Exec(ctx, "CREATE TABLE "+table+" (key text, body text)"); err != nil {
			return nil, err
		}
		if ours {
			if _, err := own(ctx, g, db, language, docs); err != nil {
				return nil, err
			}
			if err := create(ctx, g, "asked", language); err != nil {
				return nil, err
			}
			_, err = conn.Exec(ctx, `INSERT INTO `+table+` SELECT d.key, array_to_string(b.terms, ' ') FROM gear_search.doc_1 d JOIN gear_search.body_1 b ON b.doc = d.id`)
		} else {
			_, err = conn.CopyFrom(ctx, pgx.Identifier{table}, []string{"key", "body"}, pgx.CopyFromSlice(len(docs), func(i int) ([]any, error) {
				return []any{docs[i].ID, strings.ToValidUTF8(strings.ReplaceAll(docs[i].Title+"\n"+docs[i].Text, "\x00", " "), " ")}, nil
			}))
		}
		if err != nil {
			return nil, err
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("ALTER TABLE %[1]s ADD words tsvector; UPDATE %[1]s SET words = to_tsvector('%[2]s', body); CREATE INDEX ON %[1]s USING gin (words); ANALYZE %[1]s", table, config)); err != nil {
			return nil, err
		}
		return func(ctx context.Context, query string) ([]string, error) {
			if ours {
				_, err := g.PutDocuments(ctx, &gen.PutDocumentsRequest{Index: "asked", Documents: []gen.Document{{Key: "q", Texts: []gen.FieldText{{Field: "text", Text: query}}}}})
				if err != nil {
					return nil, err
				}
				if err := conn.QueryRow(ctx, "SELECT terms[2] FROM gear_search.body_2").Scan(&query); err != nil {
					return nil, err
				}
			}
			rows, err := conn.Query(ctx, fmt.Sprintf(`WITH q AS (SELECT replace(plainto_tsquery('%s', $1)::text, '&', '|')::tsquery AS q)
				SELECT key FROM %s, q WHERE words @@ q ORDER BY ts_rank(words, q, 1) DESC, key LIMIT 100`, config, table), query)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		}, nil
	}
}

func bleveIndex(_ context.Context, _ *search.Gear, _ dbtest.DB, language string, docs []text) (candidate, error) {
	dir, err := os.MkdirTemp("", "bleve")
	if err != nil {
		return nil, err
	}
	m := bleve.NewIndexMapping()
	m.DefaultAnalyzer = language
	if language == "zh" || language == "ja" || language == "ko" {
		m.DefaultAnalyzer = "cjk"
	}
	m.ScoringModel = "bm25"
	m.StoreDynamic = false
	index, err := bleve.New(dir+"/index", m)
	if err != nil {
		return nil, err
	}
	for some := range slices.Chunk(docs, 1000) {
		b := index.NewBatch()
		for _, d := range some {
			if err := b.Index(d.ID, map[string]string{"text": d.Title + "\n" + d.Text}); err != nil {
				return nil, err
			}
		}
		if err := index.Batch(b); err != nil {
			return nil, err
		}
	}
	return func(ctx context.Context, query string) ([]string, error) {
		q := bleve.NewMatchQuery(query)
		q.SetField("text")
		r, err := index.SearchInContext(ctx, bleve.NewSearchRequestOptions(q, 100, 0, false))
		if err != nil {
			return nil, err
		}
		keys := make([]string, len(r.Hits))
		for i, h := range r.Hits {
			keys[i] = h.ID
		}
		return keys, nil
	}, nil
}
