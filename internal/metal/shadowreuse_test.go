package metal

import (
	"testing"

	"raytracer/internal/webgpu"
)

// TestSvMovedDynamicSlot: with dynamic bodies in their own structure, a body
// that moved yields the box it swept (so shadow reuse re-traces only there)
// rather than a reset, and static leaves carried over unchanged are skipped.
func TestSvMovedDynamicSlot(t *testing.T) {
	leaf := func(p uint32, x float32) webgpu.AccelLeaf {
		return webgpu.AccelLeaf{Prim: p, Min: [3]float32{x, 0, 0}, Max: [3]float32{x + 1, 1, 1}}
	}
	static := []webgpu.AccelLeaf{leaf(0, 0), leaf(1, 5)}
	pack := func(dynX float32) *webgpu.AccelPack {
		return &webgpu.AccelPack{
			Geom:      []webgpu.AccelBLAS{{Leaves: static}, {Leaves: []webgpu.AccelLeaf{leaf(2, dynX)}}},
			Blockers:  []webgpu.AccelBLAS{{Leaves: static}, {Leaves: []webgpu.AccelLeaf{leaf(2, dynX)}}},
			Instances: []webgpu.AccelInstance{{BLAS: 0}, {BLAS: 1}},
			Dynamic:   true,
		}
	}
	moved, ok := svMoved(pack(10), pack(12))
	if !ok {
		t.Fatal("a moved dynamic body reset shadow reuse instead of reporting where it moved")
	}
	if len(moved) != 1 || moved[0].min != [3]float32{10, 0, 0} || moved[0].max != [3]float32{13, 1, 1} {
		t.Fatalf("moved boxes %+v, want the one box swept from x=10 to x=12", moved)
	}
	if moved, ok := svMoved(pack(10), pack(10)); !ok || len(moved) != 0 {
		t.Fatalf("an unmoved body reported %+v (ok %v)", moved, ok)
	}
}
