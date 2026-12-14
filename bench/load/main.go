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
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	eager, err := lexdata.Config(gearkit.LoadModes()["eager"])
	if err != nil {
		return err
	}
	db, drop, err := dbtest.Create(context.Background(), "search", search.Migrations)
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
	return drop()
}
