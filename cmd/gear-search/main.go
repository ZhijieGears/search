package main

import (
	"os"

	gearkit "github.com/ZhijieGears/gearkit/go"

	"github.com/ZhijieGears/search"
)

var version = "dev"

func main() {
	os.Exit(gearkit.Main(gearkit.Gear{
		Name: "search", Version: version, Manifest: search.Manifest, Open: search.Open,
	}, os.Args[1:], os.Stdout, os.Stderr))
}
