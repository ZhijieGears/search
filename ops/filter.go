package ops

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/ZhijieGears/search/gen"
)

const (
	maxFilterDepth  = 16
	maxFilterValues = 50_000
	// Beyond this many values PostgreSQL 18 compares arrays value by value (&& has no hash), 3.8 s for 2500 values and
	// 200,000 documents; = ANY of a constant hashes them, 0.2 s.
	overlapValues = 64
)

// query collects the arguments of one SQL statement; a value of the request is only ever an argument.
type query struct{ args []any }

func (q *query) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

// Filter fields are stored by their place in the settings: the tag 3:red for the value red of the fourth one and the
// tag 3 for having any (migrations/00001_indexes.sql).
func tag(field int, value string) string { return strconv.Itoa(field) + ":" + value }

func hasTag(field int) string { return strconv.Itoa(field) }

type filterSQL struct {
	q        *query
	settings *gen.Settings
	values   int
}

// where writes the filter as a condition on the table doc_<generation> with the alias d.
func (q *query) where(f *gen.Filter, s *gen.Settings) (string, error) {
	return (&filterSQL{q: q, settings: s}).write(f, 1)
}

func (c *filterSQL) write(f *gen.Filter, depth int) (string, error) {
	if depth > maxFilterDepth {
		return "", invalid("the filter is nested more than %d deep", maxFilterDepth)
	}
	kinds := 0
	for _, set := range []bool{f.All != nil, f.Any != nil, f.Not != nil, f.Field.Set} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return "", invalid("a filter has exactly one of all, any, not and field")
	}
	if !f.Field.Set && (f.In != nil || f.From.Set || f.To.Set || f.Exists.Set) {
		return "", invalid("in, from, to and exists belong to a field")
	}
	switch {
	case f.Field.Set:
		return c.field(f)
	case f.Not != nil:
		s, err := c.write(f.Not, depth+1)
		return "(NOT " + s + ")", err
	case f.Any != nil:
		return c.join(f.Any, " OR ", "false", depth)
	}
	return c.join(f.All, " AND ", "true", depth)
}

func (c *filterSQL) join(list []gen.Filter, with, empty string, depth int) (string, error) {
	if len(list) == 0 {
		return empty, nil
	}
	parts := make([]string, len(list))
	for i := range list {
		var err error
		if parts[i], err = c.write(&list[i], depth+1); err != nil {
			return "", err
		}
	}
	return "(" + strings.Join(parts, with) + ")", nil
}

func (c *filterSQL) field(f *gen.Filter) (string, error) {
	i, field := filterField(c.settings, f.Field.Value)
	if field == nil {
		return "", invalid("the index has no filter field %s", f.Field.Value)
	}
	kinds := 0
	for _, set := range []bool{f.In != nil, f.From.Set || f.To.Set, f.Exists.Set} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return "", invalid("the condition on %s has exactly one of in, from or to, and exists", field.Name)
	}
	if c.values += len(f.In); c.values > maxFilterValues {
		return "", invalid("the filter has more than %d values", maxFilterValues)
	}
	if field.Type == gen.FilterFieldTypeKeyword {
		return c.keyword(f, i, field.Name)
	}
	return c.number(f, i, field)
}

func (c *filterSQL) keyword(f *gen.Filter, i int, name gen.Name) (string, error) {
	if f.From.Set || f.To.Set {
		return "", invalid("%s is a keyword field and has no order for from and to", name)
	}
	if f.Exists.Set {
		s := "(d.tags @> " + c.q.arg([]string{hasTag(i)}) + "::text[])"
		if !f.Exists.Value {
			s = "(NOT " + s + ")"
		}
		return s, nil
	}
	if len(f.In) == 0 {
		return "false", nil
	}
	tags := make([]string, len(f.In))
	for k, v := range f.In {
		if err := storable(v); err != nil {
			return "", err
		}
		tags[k] = tag(i, v)
	}
	if len(tags) <= overlapValues {
		return "(d.tags && " + c.q.arg(tags) + "::text[])", nil
	}
	return "EXISTS (SELECT FROM unnest(d.tags) t WHERE t = ANY(" + c.q.arg(tags) + "::text[]))", nil
}

func (c *filterSQL) number(f *gen.Filter, i int, field *gen.FilterField) (string, error) {
	column := fmt.Sprintf("d.numbers[%d]", i+1)
	if f.Exists.Set {
		if f.Exists.Value {
			return "(" + column + " IS NOT NULL)", nil
		}
		return "(" + column + " IS NULL)", nil
	}
	parse := func(v string) (string, error) {
		n, ok := numeric(field.Type, v)
		if !ok {
			return "", invalid("%q is no %s, which the field %s holds", v, field.Type, field.Name)
		}
		return n, nil
	}
	if f.In != nil {
		values := make([]string, len(f.In))
		for k, v := range f.In {
			var err error
			if values[k], err = parse(v); err != nil {
				return "", err
			}
		}
		return "coalesce(" + column + " = ANY(" + c.q.arg(values) + "::text[]::numeric[]), false)", nil
	}
	var parts []string
	for _, end := range []struct {
		v  gen.OptString
		op string
	}{{f.From, ">="}, {f.To, "<"}} {
		if !end.v.Set {
			continue
		}
		n, err := parse(end.v.Value)
		if err != nil {
			return "", err
		}
		parts = append(parts, column+" "+end.op+" "+c.q.arg(n)+"::text::numeric")
	}
	// A document without the number compares as unknown, which NOT would leave unknown.
	return "coalesce(" + strings.Join(parts, " AND ") + ", false)", nil
}

// storable refuses what PostgreSQL's text does not hold.
func storable(s string) error {
	if strings.IndexByte(s, 0) >= 0 || !utf8.ValidString(s) {
		return invalid("a string holds U+0000 or is not valid UTF-8")
	}
	return nil
}
