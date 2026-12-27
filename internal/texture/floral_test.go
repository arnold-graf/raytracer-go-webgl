package texture

import (
	"bytes"
	"testing"
)

// The pattern must hold for any seed, not only the one in use.
func TestFloral(t *testing.T) {
	for seed := int64(1); seed <= 4; seed++ {
		g := newFloral(256, seed)
		var sum [3]float64
		for i := 0; i < len(g.px); i += 4 {
			for k := range sum {
				sum[k] += g.px[i+k]
			}
			if c := g.px[i] + g.px[i+1] + g.px[i+2]; c > 1.0001 {
				t.Fatalf("seed %d: texel %d is covered %.3f times", seed, i/4, c)
			}
		}
		for k, v := range sum {
			if share := v / (256 * 256); share < 0.02 || share > 0.4 {
				t.Errorf("seed %d: layer %d covers %.3f of the tile", seed, k, share)
			}
		}
		for i, c := range g.cells {
			// Leaves mark no flag; every heavy cell must hold a flower.
			if c.heavy && !c.used {
				t.Errorf("seed %d: heavy cell %d has no flower", seed, i)
			}
		}
		if !bytes.Equal(g.pack(), newFloral(256, seed).pack()) {
			t.Errorf("seed %d: drawn differently the second time", seed)
		}
	}
}

// Each border corner joins three cells, which only holds if the diagram closes
// up across the tile's edges.
func TestFloralTorus(t *testing.T) {
	g := newFloral(16, 3)
	for i, n := range g.next {
		if len(n) != 3 {
			t.Fatalf("corner %d has %d neighbours, want 3", i, len(n))
		}
	}
}
