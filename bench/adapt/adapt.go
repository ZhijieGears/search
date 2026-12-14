// Package adapt has what the candidates share: the filter of a request as a condition on the Gear's documents, which
// every candidate in the same database can use.
package adapt

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/ZhijieGears/search/gen"
)

// Fields are the filter fields of the benches' indexes, in the order of their settings; number and time fields have
// their values in d.numbers.
var Fields = map[string][]gen.FilterFieldType{
	"shelf": {gen.FilterFieldTypeKeyword}, "reader": {gen.FilterFieldTypeKeyword}, "group": {gen.FilterFieldTypeKeyword},
	"price": {gen.FilterFieldTypeNumber}, "added": {gen.FilterFieldTypeTime},
}

var places = map[string]int{"shelf": 0, "reader": 1, "price": 2, "added": 3, "group": 0}

type Args struct{ List []any }

func (a *Args) Add(v any) string {
	a.List = append(a.List, v)
	return "$" + strconv.Itoa(len(a.List))
}

func Request(c map[string]any, into interface{ UnmarshalJSON(b []byte) error }) {
	b, err := json.Marshal(c["request"])
	if err == nil {
		err = into.UnmarshalJSON(b)
	}
	if err != nil {
		panic(err)
	}
}

func Where(a *Args, f *gen.Filter) string {
	join := func(list []gen.Filter, with, empty string) string {
		parts := []string{empty}
		for i := range list {
			parts = append(parts, Where(a, &list[i]))
		}
		return "(" + strings.Join(parts, with) + ")"
	}
	switch {
	case f.All != nil:
		return join(f.All, " AND ", "true")
	case f.Any != nil:
		return join(f.Any, " OR ", "false")
	case f.Not != nil:
		return "(NOT " + Where(a, f.Not) + ")"
	}
	name := string(f.Field.Value)
	place := places[name]
	if Fields[name][0] == gen.FilterFieldTypeKeyword {
		if f.Exists.Set {
			return fmt.Sprintf("(('%d' = ANY(d.tags)) = %s)", place, a.Add(f.Exists.Value))
		}
		tags := make([]string, len(f.In))
		for i, v := range f.In {
			tags[i] = fmt.Sprintf("%d:%s", place, v)
		}
		if len(tags) > 64 {
			return "EXISTS (SELECT FROM unnest(d.tags) t WHERE t = ANY(" + a.Add(tags) + "::text[]))"
		}
		return "(d.tags && " + a.Add(tags) + "::text[])"
	}
	column := fmt.Sprintf("d.numbers[%d]", place+1)
	number := func(v string) string {
		if Fields[name][0] == gen.FilterFieldTypeTime {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				panic(err)
			}
			v = strconv.FormatInt(t.UnixMicro(), 10)
		}
		return a.Add(v) + "::text::numeric"
	}
	parts := []string{column + " IS NOT NULL"}
	if f.Exists.Set && !f.Exists.Value {
		return "(" + column + " IS NULL)"
	}
	if f.In != nil {
		var any []string
		for _, v := range f.In {
			any = append(any, column+" = "+number(v))
		}
		parts = append(parts, "("+strings.Join(any, " OR ")+")")
	}
	if f.From.Set {
		parts = append(parts, column+" >= "+number(f.From.Value))
	}
	if f.To.Set {
		parts = append(parts, column+" < "+number(f.To.Value))
	}
	return "(" + strings.Join(parts, " AND ") + ")"
}
