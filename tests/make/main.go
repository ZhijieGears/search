// Command make writes the fixtures and cases whose expected values a reference implementation computes from the
// contract (contract/openapi.yaml) by comparing every document with every word (ref.go). It knows the terms of a
// text because it puts the text together from words whose terms are listed, and never calls the Gear.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

type object = map[string]any

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "make <directory>")
		os.Exit(2)
	}
	if err := write(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type suite struct {
	fixtures map[string][]object
	cases    map[string][]object
	echo     map[string][]string
}

func step(operation string, request object) object {
	return object{"operation": operation, "request": request}
}

// expect adds a case; response is the whole expected answer.
func (s *suite) expect(operation, note, fixture string, given []object, request, response object) {
	c := object{"note": note, "source": "reference", "request": request}
	for k, v := range response {
		c[k] = v
	}
	if fixture != "" {
		c["fixture"] = fixture
	}
	if given != nil {
		c["given"] = given
	}
	s.cases[operation] = append(s.cases[operation], c)
}

func write(dir string) error {
	s := &suite{fixtures: map[string][]object{}, cases: map[string][]object{}, echo: map[string][]string{"listDocuments": {"documents.put_at"}}}
	library(s)
	languages(s)
	vectors(s)
	completions(s)
	documents(s)
	for name, steps := range s.fixtures {
		if err := save(filepath.Join(dir, "fixtures", name+".json"), object{"steps": steps}); err != nil {
			return err
		}
	}
	for op, cases := range s.cases {
		f := object{"operation": op, "cases": cases}
		if e := s.echo[op]; e != nil {
			f["echo"] = e
		}
		if err := save(filepath.Join(dir, "cases", op+".json"), f); err != nil {
			return err
		}
	}
	return nil
}

func save(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return err
	}
	out := b.Bytes()
	for _, mark := range []string{`{"fixture":`, `{"given":`, `{"hits":`, `{"operation":`} {
		out = bytes.ReplaceAll(out, []byte(","+mark), []byte(",\n"+mark))
	}
	return os.WriteFile(path, out, 0o600)
}

// dice gives the same numbers on every run and machine: the minimal standard generator of Park and Miller (1988,
// https://doi.org/10.1145/63039.63042).
type dice uint64

func (d *dice) roll(n int) int {
	*d = *d * 48271 % 2147483647
	return int(*d) % n
}

func pick[T any](d *dice, list []T) T { return list[d.roll(len(list))] }

func some[T comparable](d *dice, list []T, n int) []T {
	var out []T
	for len(out) < n {
		if v := pick(d, list); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}
