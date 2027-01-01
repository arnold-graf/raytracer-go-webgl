package metal

import (
	"math"
	"math/rand"
	"slices"
	"testing"
)

// svMergeSlow is the definition svMerge computes faster.
func svMergeSlow(bs []svBox, n int) []svBox {
	for len(bs) > n {
		best, cost := 0, math.Inf(1)
		for i := 0; i+1 < len(bs); i++ {
			if c := svArea(svUnion(bs[i], bs[i+1])) - svArea(bs[i]) - svArea(bs[i+1]); c < cost {
				best, cost = i, c
			}
		}
		bs[best] = svUnion(bs[best], bs[best+1])
		bs = append(bs[:best+1], bs[best+2:]...)
	}
	return bs
}

func TestSVMergeMatchesDefinition(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 50; round++ {
		bs := make([]svBox, rng.Intn(300))
		for i := range bs {
			for k := 0; k < 3; k++ {
				bs[i].min[k] = float32(rng.Intn(40)) / 4 // ties happen
				bs[i].max[k] = bs[i].min[k] + float32(1+rng.Intn(4))/4
			}
		}
		want := svMergeSlow(slices.Clone(bs), 16)
		if got := svMerge(slices.Clone(bs), 16); !slices.Equal(got, want) {
			t.Fatalf("round %d: %d boxes merge differently", round, len(bs))
		}
	}
}

// A crowd's boxes are grouped first; every box must still be covered.
func TestSVMergeCoversACrowd(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	bs := make([]svBox, 4000)
	for i := range bs {
		for k := 0; k < 3; k++ {
			bs[i].min[k] = rng.Float32()*40 - 20
			bs[i].max[k] = bs[i].min[k] + rng.Float32()*0.3
		}
	}
	got := svMerge(slices.Clone(bs), 16)
	if len(got) > 16 {
		t.Fatalf("%d boxes, want at most 16", len(got))
	}
	for _, b := range bs {
		if !slices.ContainsFunc(got, func(g svBox) bool { return svUnion(g, b) == g }) {
			t.Fatal("a swept box is not covered")
		}
	}
}
