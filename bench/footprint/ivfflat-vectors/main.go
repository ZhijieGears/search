package main

import (
	"github.com/ZhijieGears/search/bench/adapt/ivfflat"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/bench/footprint/measure"
)

func main() { measure.Run(cases.Nearest, ivfflat.Prepare, ivfflat.Run) }
