package ops

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/text/language"

	"github.com/ZhijieGears/search/gen"
)

// Dimensions above which pgvector 1.0.0 builds no HNSW index (its README, section HNSW).
const (
	maxGraphFull = 2000
	maxGraphHalf = 4000
)

func checkSettings(s *gen.Settings) error {
	for _, l := range s.Languages {
		if _, err := language.Parse(string(l)); err != nil {
			return invalid("%q is not a language tag", l)
		}
	}
	if dup, ok := repeated(s.TextFields); ok {
		return invalid("the text field %s comes twice", dup)
	}
	names := make([]gen.Name, len(s.FilterFields))
	for i := range s.FilterFields {
		f := &s.FilterFields[i]
		names[i] = f.Name
		f.Facet.SetTo(f.Facet.Or(false))
		if f.Facet.Value && f.Type != gen.FilterFieldTypeKeyword {
			return invalid("%s is no keyword field and has no facet", f.Name)
		}
	}
	if dup, ok := repeated(names); ok {
		return invalid("the filter field %s comes twice", dup)
	}
	if s.FilterFields == nil {
		s.FilterFields = []gen.FilterField{}
	}
	if s.Vector.Set {
		s.Vector.Value.Precision.SetTo(s.Vector.Value.Precision.Or(gen.VectorSettingsPrecisionHalf))
	}
	return nil
}

func repeated[T comparable](list []T) (T, bool) {
	for i, v := range list {
		if slices.Contains(list[:i], v) {
			return v, true
		}
	}
	var none T
	return none, false
}

func textField(s *gen.Settings, name gen.Name) (int, bool) {
	i := slices.Index(s.TextFields, name)
	return i, i >= 0
}

func filterField(s *gen.Settings, name gen.Name) (int, *gen.FilterField) {
	for i := range s.FilterFields {
		if s.FilterFields[i].Name == name {
			return i, &s.FilterFields[i]
		}
	}
	return 0, nil
}

func half(v gen.VectorSettings) bool {
	return v.Precision.Or(gen.VectorSettingsPrecisionHalf) == gen.VectorSettingsPrecisionHalf
}

func hasGraph(v gen.VectorSettings) bool {
	if half(v) {
		return v.Dimensions <= maxGraphHalf
	}
	return v.Dimensions <= maxGraphFull
}

// numeric writes the value of a number or time field as PostgreSQL stores it: the number, or the microseconds since
// 1970.
func numeric(t gen.FilterFieldType, value string) (string, bool) {
	if t == gen.FilterFieldTypeTime {
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return "", false
		}
		return strconv.FormatInt(at.UnixMicro(), 10), true
	}
	digits := strings.TrimPrefix(value, "-")
	whole, fraction, point := strings.Cut(digits, ".")
	number := func(s string) bool {
		return s != "" && strings.Trim(s, "0123456789") == ""
	}
	if len(value) > 100 || !number(whole) || (point && !number(fraction)) {
		return "", false
	}
	return value, true
}
