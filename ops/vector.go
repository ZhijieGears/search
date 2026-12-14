package ops

import (
	"math"

	"github.com/ZhijieGears/search/gen"
)

// The greatest number of IEEE 754 binary16, which halfvec of pgvector 1.0.0 stores.
const maxHalf = 65504

// checkVector holds a vector against every generation with vectors of its model; there has to be one.
func checkVector(what string, model gen.Model, values gen.VectorValues, gs []*generation) error {
	found, any := false, false
	for _, g := range gs {
		v, ok := g.settings.Vector.Get()
		any = any || ok
		if !ok || v.Model != model {
			continue
		}
		found = true
		if len(values) != v.Dimensions {
			return invalid("%q: the vector has %d dimensions, the index %d", what, len(values), v.Dimensions)
		}
		zero := true
		for _, x := range values {
			f := math.Abs(float64(x))
			if math.IsNaN(f) || math.IsInf(f, 0) || (half(v) && f > maxHalf) {
				return invalid("%q: the vector holds %v, which the index cannot store", what, x)
			}
			zero = zero && !(f > 0 && (!half(v) || f >= minHalf))
		}
		if zero && v.Distance == gen.VectorSettingsDistanceCosine {
			return invalid("%q: a vector of zeros has no direction for the cosine distance", what)
		}
	}
	if !any {
		return conflict(CodeNoVectors, "the index holds no vectors")
	}
	if !found {
		return conflict(CodeModelMismatch, "the index holds no vectors of the model %s", model)
	}
	return nil
}

// Smaller values become zero in binary16: half of the least subnormal, 2^-25.
const minHalf = 0x1p-24
