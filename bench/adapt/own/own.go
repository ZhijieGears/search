// Package own calls the Gear's operations.
package own

import (
	"context"

	"github.com/ZhijieGears/search/bench/adapt"
	"github.com/ZhijieGears/search/bench/adapt/store"
	"github.com/ZhijieGears/search/gen"
)

func give[T any](v T, err error) any {
	if err != nil {
		return err
	}
	return v
}

func PrepareText(c map[string]any) any {
	r := &gen.SearchTextRequest{}
	adapt.Request(c, r)
	store.Open()
	return r
}

func SearchText(in any) any {
	return give(store.Open().Gear.SearchText(context.Background(), in.(*gen.SearchTextRequest)))
}

func PrepareVectors(c map[string]any) any {
	r := &gen.SearchVectorsRequest{}
	adapt.Request(c, r)
	store.Open()
	return r
}

func SearchVectors(in any) any {
	return give(store.Open().Gear.SearchVectors(context.Background(), in.(*gen.SearchVectorsRequest)))
}
