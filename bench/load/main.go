package main

import (
	"context"
	"fmt"
	"os"

	"github.com/ZhijieGears/devkit/go/bench"
	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database/dbtest"

	"github.com/ZhijieGears/search"
	"github.com/ZhijieGears/search/internal/lexdata"
)

func main() {
	fmt.Fprintln(os.Stderr, run())
	os.Exit(1)
}

// run does not come back when all goes well: bench.Load of devkit v0.17.0 ends the program. The database goes a day
// later (dbtest of gearkit v0.7.0).
func run() error {
	eager, err := lexdata.Config(gearkit.LoadModes()["eager"])
	if err != nil {
		return err
	}
	db, _, err := dbtest.Create(context.Background(), "search", search.Migrations)
	if err != nil {
		return err
	}
	bench.Load(func(lazy bool) (bench.Units, error) {
		c := eager
		if lazy {
			c.Lazy = gearkit.LoadModes()["lazy"].Lazy
		}
		c.Database = db.URL
		_, units, err := search.New("", c)
		return units, err
	})
	return nil
}
