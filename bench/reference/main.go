// Command reference writes what PostgreSQL 18.7 and pgvector 1.0.0 answer to the cases into tests/sources, for
// reference_test.go: go run ./reference in bench/.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/ZhijieGears/search/bench/adapt/exact"
	"github.com/ZhijieGears/search/bench/adapt/store"
	"github.com/ZhijieGears/search/bench/adapt/tsrank"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/gen"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	var server, extension string
	err := store.Open().Owner.QueryRow(context.Background(), "SELECT split_part(version(), ' on ', 1), (SELECT extversion FROM pg_extension WHERE extname = 'vector')").Scan(&server, &extension)
	if err != nil {
		return err
	}
	found, err := entries(cases.Text, tsrank.Prepare, tsrank.Run, func(out any) map[string]any {
		h, _ := out.(*gen.TextHits)
		keys := []string{}
		for _, x := range h.Hits {
			keys = append(keys, string(x.Key))
		}
		slices.Sort(keys)
		return map[string]any{"total": h.Total, "keys": keys, "facets": h.Facets}
	})
	if err != nil {
		return err
	}
	err = save("postgresql-search-text.json", "PostgreSQL 全文检索", server, server,
		"to_tsvector with the english stemmer and no stop words, title A, body B; bench/adapt/tsrank; keys are those of the page, sorted", found)
	if err != nil {
		return err
	}
	near, err := entries(cases.Nearest, exact.Prepare, exact.Run, func(out any) map[string]any {
		h, _ := out.(*gen.VectorHits)
		return map[string]any{"hits": h.Hits}
	})
	if err != nil {
		return err
	}
	return save("pgvector-search-vectors.json", "pgvector 逐个比较", extension, server, "ORDER BY distance without an index; bench/adapt/exact", near)
}

func entries(part string, prepare func(c map[string]any) any, run func(in any) any, what func(any) map[string]any) ([]map[string]any, error) {
	src, err := cases.Of(part)
	if err != nil {
		return nil, err
	}
	src.Generate = nil
	list, _, err := src.Read(part, "..")
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, c := range list {
		r := run(prepare(c))
		if err, ok := r.(error); ok {
			return nil, fmt.Errorf("%v: %w", c["note"], err)
		}
		e := what(r)
		e["note"] = c["note"]
		out = append(out, e)
	}
	return out, nil
}

func save(file, name, version, runtime, settings string, list []map[string]any) error {
	b, err := json.MarshalIndent(map[string]any{
		"reference": map[string]any{"name": name, "version": version, "runtime": runtime, "settings": settings}, "entries": list,
	}, "", " ")
	if err != nil {
		return err
	}
	dir := filepath.Join("..", "tests", "sources")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, file), append(b, '\n'), 0o600)
}
