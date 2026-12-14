package main

import (
	"github.com/ZhijieGears/search/bench/adapt/tsrank"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/bench/footprint/measure"
)

func main() { measure.Run(cases.Text, tsrank.Prepare, tsrank.Run) }
