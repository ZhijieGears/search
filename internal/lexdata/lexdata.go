// Package lexdata gives the tests and benches of the Gear the lexical Gear with the two data packages the search
// uses (gear.yaml, needs).
package lexdata

import (
	"os"
	"path/filepath"
	"slices"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/datapack"
	"github.com/ZhijieGears/lexical"
	"go.yaml.in/yaml/v4"
)

// Config puts the lexical Gear's data into c. The packages come from the cache of gearkit v0.7.0 and stay in a
// directory of their own there, so that a run copies nothing.
func Config(c gearkit.Config) (gearkit.Config, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return c, err
	}
	dir := filepath.Join(cache, "gears", "need", "search", "lexical")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return c, err
	}
	manifest, err := only("opencc", "pinyin")
	if err != nil {
		return c, err
	}
	if err := datapack.Install(dir, manifest); err != nil {
		return c, err
	}
	c.Needs = map[string]gearkit.Needed{"lexical": {Data: dir}}
	return c, nil
}

func only(names ...string) ([]byte, error) {
	var m map[string]any
	if err := yaml.Unmarshal(lexical.Manifest, &m); err != nil {
		return nil, err
	}
	data, _ := m["data"].([]any)
	m["data"] = slices.DeleteFunc(data, func(d any) bool {
		p, _ := d.(map[string]any)
		n, _ := p["name"].(string)
		return !slices.Contains(names, n)
	})
	return yaml.Marshal(m)
}
