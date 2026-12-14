package main

import (
	"github.com/ZhijieGears/search/bench/adapt/own"
	"github.com/ZhijieGears/search/bench/cases"
	"github.com/ZhijieGears/search/bench/footprint/measure"
)

func main() { measure.Run(cases.Nearest, own.PrepareVectors, own.SearchVectors) }
