package main

import (
	"github.com/ZhijieGears/search/bench/adapt/exact"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/bench/footprint/measure"
)

func main() { measure.Run(cases.Nearest, exact.Prepare, exact.Run) }
