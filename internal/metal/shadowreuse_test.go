package metal

import (
	"testing"

	"raytracer/internal/scenepack"
)

// TestSweptLeaves: a dynamic body that moved yields the box it swept (so shadow
// reuse re-traces only there), one that did not yields nothing, and a primitive
// without a leaf of its own asks for a rebuild.
func TestSweptLeaves(t *testing.T) {
	sphere := func(x float32) scenepack.GPUPrimitive {
		return scenepack.GPUPrimitive{GeoA: [4]float32{x, 0, 0, 1}}
	}
	prims := []scenepack.GPUPrimitive{sphere(0), sphere(5), sphere(10)}
	var bl scenepack.AccelBLAS
	for i := range prims {
		l, ok := scenepack.AccelLeafFor(prims, uint32(i))
		if !ok {
			t.Fatal("a sphere has no bounds")
		}
		l.Dyn = i > 0
		bl.Leaves = append(bl.Leaves, l)
	}
	dyn := dynLeaves(bl, prims)
	if len(dyn) != 2 || dyn[2].at != 2 {
		t.Fatalf("dynamic leaves %+v, want primitives 1 and 2", dyn)
	}
	prims[2] = sphere(12)
	spans := [][2]int{{1, 3}}
	moved, swept, ok := sweptLeaves(dyn, prims, spans)
	if !ok || len(moved) != 1 || moved[0] != 2 {
		t.Fatalf("moved %v (ok %v), want primitive 2", moved, ok)
	}
	if swept[0].min != [3]float32{9, -1, -1} || swept[0].max != [3]float32{13, 1, 1} {
		t.Fatalf("swept %+v, want the one box from x=9 to x=13", swept[0])
	}
	if moved, _, ok := sweptLeaves(dyn, prims, spans); !ok || len(moved) != 0 {
		t.Fatalf("a body at rest reported %v (ok %v)", moved, ok)
	}
	if _, _, ok := sweptLeaves(dyn, prims, [][2]int{{0, 1}}); ok {
		t.Fatal("a primitive with no dynamic leaf was accepted for a refit")
	}
}
