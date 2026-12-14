package main

import (
	"os"

	gearkit "github.com/ZhijieGears/gearkit/go"
	"github.com/ZhijieGears/gearkit/go/database"
	"github.com/ZhijieGears/lexical"

	"github.com/ZhijieGears/search"
)

var version = "dev"

func main() {
	os.Exit(gearkit.Main(gearkit.Gear{
		Name: "search", Version: version, Manifest: search.Manifest, Open: search.Open,
		Needs:     map[string][]byte{"lexical": lexical.Manifest},
		Databases: map[string]gearkit.Database{"search": database.For(search.Migrations)},
	}, os.Args[1:], os.Stdout, os.Stderr))
}
