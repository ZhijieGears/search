package cases

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ZhijieGears/search/internal/casejson"
)

type Source struct {
	File     string
	Select   func(c map[string]any) bool
	Generate func() []map[string]any
}

// The parts that are measured; the names are those of candidates.yaml.
const (
	Text    = "全文检索、相关性与分面"
	Nearest = "向量近邻检索"
)

var Sources = map[string]Source{
	// Typos, marked words and what the documents hold are the Gear's own; what is compared is finding and counting.
	Text: {File: "searchText.json", Select: func(c map[string]any) bool {
		r, _ := c["request"].(map[string]any)
		q, _ := r["query"].(map[string]any)
		return c["fixture"] == "library" && q["typos"] == nil && r["highlight"] == nil && r["include"] == nil
	}, Generate: wordCases},
	Nearest: {File: "searchVectors.json", Select: func(c map[string]any) bool { f, _ := c["fixture"].(string); return f != "" }, Generate: vectorCases},
}

func Of(part string) (Source, error) {
	s, ok := Sources[part]
	if !ok {
		return Source{}, fmt.Errorf("no case source for part %q in bench/cases", part)
	}
	return s, nil
}

func (s Source) Read(part, root string) ([]map[string]any, []string, error) {
	var out []map[string]any
	var echo []string
	if s.File != "" {
		b, err := os.ReadFile(filepath.Join(root, "tests", "cases", s.File))
		if err != nil {
			return nil, nil, err
		}
		var f struct {
			Echo  []string         `json:"echo"`
			Cases []map[string]any `json:"cases"`
		}
		if err := casejson.Decode(b, &f); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", s.File, err)
		}
		echo = f.Echo
		for _, c := range f.Cases {
			c = casejson.ForBuild(c)
			if s.Select == nil || s.Select(c) {
				out = append(out, c)
			}
		}
	}
	if s.Generate != nil {
		out = append(out, s.Generate()...)
	}
	if len(out) == 0 {
		return nil, nil, fmt.Errorf("%s: no cases selected from the file %q and none generated", part, s.File)
	}
	return out, echo, nil
}
