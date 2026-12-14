// Command relevance puts a judged collection into an index and reports how well each candidate ranks it: the nDCG of
// the first 10 and the recall of the first 100 (Järvelin and Kekäläinen 2002, https://doi.org/10.1145/582415.582418), over
// the queries with a judgement. Run in bench/:
//
//	go run ./relevance <directory> <collection> <language> [<candidate>…]
//
// with <collection>-corpus.jsonl (id, title, text), <collection>-queries.jsonl (id, text) and
// <collection>-qrels.jsonl (query-id, corpus-id, score) in the directory.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database/dbtest"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/internal/lexdata"
)

type text struct{ ID, Title, Text string }

type collection struct {
	docs, queries []text
	relevant      map[string]map[string]float64
}

type candidate func(ctx context.Context, query string) ([]string, error)

// scratch is the directory for what a candidate keeps in files of its own.
var scratch string

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) (err error) {
	if len(args) < 3 {
		return errors.New("relevance <directory> <collection> <language> [<candidate>…]")
	}
	if os.Getenv("TMPDIR") == "" {
		return errors.New("set TMPDIR to a directory on disk: bleve writes hundreds of MB")
	}
	if scratch, err = os.MkdirTemp("", "relevance"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	c, err := read(args[0], args[1])
	if err != nil {
		return err
	}
	config, err := lexdata.Config(gearkit.Config{})
	if err != nil {
		return err
	}
	db, drop, err := dbtest.Create(ctx, "search", search.Migrations)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, drop()) }()
	config.Database = db.URL
	g, _, err := search.New("", config)
	if err != nil {
		return err
	}
	defer g.Close()
	fmt.Printf("%s: %d documents, %d queries with judgements\n", args[1], len(c.docs), len(c.relevant))
	for _, k := range candidates {
		if len(args) > 3 && !slices.Contains(args[3:], k.name) {
			continue
		}
		start := time.Now()
		answer, err := k.load(ctx, g, db, args[2], c.docs)
		if err != nil {
			return fmt.Errorf("%s: %w", k.name, err)
		}
		loaded := time.Since(start)
		ndcg, recall, took, err := c.judge(ctx, answer)
		if err != nil {
			return fmt.Errorf("%s: %w", k.name, err)
		}
		slices.Sort(took)
		fmt.Printf("%s\tnDCG@10 %.4f\tR@100 %.4f\t(not a measurement: loaded in %.0f s, query median %.1f ms, 95%% %.1f ms)\n", k.name, ndcg, recall, loaded.Seconds(),
			took[len(took)/2].Seconds()*1000, took[len(took)*95/100].Seconds()*1000)
	}
	return nil
}

func read(dir, name string) (*collection, error) {
	c := &collection{relevant: map[string]map[string]float64{}}
	lines := func(what string, f func(b []byte) error) error {
		h, err := os.Open(filepath.Join(dir, name+"-"+what+".jsonl"))
		if err != nil {
			return err
		}
		defer func() { _ = h.Close() }()
		s := bufio.NewScanner(h)
		s.Buffer(nil, 1<<24)
		for s.Scan() {
			if err := f(s.Bytes()); err != nil {
				return fmt.Errorf("%s: %w", what, err)
			}
		}
		return s.Err()
	}
	into := func(list *[]text) func(b []byte) error {
		return func(b []byte) error {
			var t text
			err := json.Unmarshal(b, &t)
			*list = append(*list, t)
			return err
		}
	}
	return c, errors.Join(lines("corpus", into(&c.docs)), lines("queries", into(&c.queries)), lines("qrels", func(b []byte) error {
		var q struct {
			Query  string  `json:"query-id"`
			Corpus string  `json:"corpus-id"`
			Score  float64 `json:"score"`
		}
		if err := json.Unmarshal(b, &q); err != nil || q.Score <= 0 {
			return err
		}
		if c.relevant[q.Query] == nil {
			c.relevant[q.Query] = map[string]float64{}
		}
		c.relevant[q.Query][q.Corpus] = q.Score
		return nil
	}))
}

func (c *collection) judge(ctx context.Context, answer candidate) (ndcg, recall float64, took []time.Duration, err error) {
	n := 0.0
	for _, q := range c.queries {
		relevant := c.relevant[q.ID]
		if len(relevant) == 0 {
			continue
		}
		start := time.Now()
		keys, err := answer(ctx, q.Text)
		if err != nil {
			return 0, 0, nil, err
		}
		took = append(took, time.Since(start))
		gain, found := 0.0, 0.0
		for i, k := range keys[:min(len(keys), 100)] {
			if s := relevant[k]; s > 0 {
				found++
				if i < 10 {
					gain += s / math.Log2(float64(i)+2)
				}
			}
		}
		best := make([]float64, 0, len(relevant))
		for _, s := range relevant {
			best = append(best, s)
		}
		slices.SortFunc(best, func(a, b float64) int { return int(b - a) })
		ideal := 0.0
		for i, s := range best[:min(len(best), 10)] {
			ideal += s / math.Log2(float64(i)+2)
		}
		ndcg += gain / ideal
		recall += found / float64(len(relevant))
		n++
	}
	return ndcg / n, recall / n, took, nil
}
