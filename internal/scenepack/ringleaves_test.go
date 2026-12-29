package scenepack

import (
	"math"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// SplitRings covers all of a solid ring, turned and moved, with boxes that
// leave its middle free, and touches nothing else.
func TestSplitRings(t *testing.T) {
	xf := scene.NewRigidTransform(20, 30, 0, vec.New(5, 6, 7))
	s := &scene.Scene{
		Boxes: []scene.Box{{Max: vec.New(1, 1, 1)}},
		Rings: []scene.Ring{
			{CX: 1, CY: 2, CZ: 3, Radius: 14, Height: 0.9, Thickness: 3, Surface: scene.Surface{Xform: xf}},
			{Radius: 2},
			{Radius: 14, Height: 0.3, Thickness: 0.5, ArcFrom: 10, ArcSweep: 70},
		},
	}
	prims := PackPrimitives(s)
	pack := func() *AccelPack {
		var ls []AccelLeaf
		for i := range prims {
			l, ok := AccelLeafFor(prims, uint32(i))
			if !ok {
				t.Fatalf("prim %d has no bounds", i)
			}
			ls = append(ls, l)
		}
		return &AccelPack{Geom: []AccelBLAS{{Leaves: ls}}, Blockers: []AccelBLAS{{}}}
	}
	p := pack()
	p.SplitRings(prims, nil)
	if n := len(p.Geom[0].Leaves); n != 2+ringLeaves+4 {
		t.Fatalf("%d leaves, want %d", n, 2+ringLeaves+4)
	}
	held := func(w vec.V) bool {
		for _, l := range p.Geom[0].Leaves {
			in := prims[l.Prim].GeoB[1] > 0 && prims[l.Prim].Meta[0] == primRing
			for x, v := range [3]float64{w.X, w.Y, w.Z} {
				in = in && v >= float64(l.Min[x])-1e-4 && v <= float64(l.Max[x])+1e-4
			}
			if in {
				return true
			}
		}
		return false
	}
	for k := 0; k < 720; k++ {
		sin, cos := math.Sincos(float64(k) * math.Pi / 360)
		for _, d := range []float64{12.5, 15.5} {
			for _, y := range []float64{-0.45, 0.45} {
				if w := xf.ToWorld(vec.New(1+d*cos, 2+y, 3+d*sin)); !held(w) {
					t.Fatalf("point %v of the ring is outside its boxes", w)
				}
			}
		}
	}
	if held(xf.ToWorld(vec.New(1, 2, 3))) {
		t.Fatal("the middle of the ring is in one of its boxes")
	}
	for a := 10.0; a <= 80; a++ {
		sin, cos := math.Sincos(a * math.Pi / 180)
		if w := vec.New(14.25*cos, 0.15, -14.25*sin); !held(w) {
			t.Fatalf("point %v of the arc is outside its boxes", w)
		}
	}
	if held(vec.New(-14, 0, 0)) {
		t.Fatal("the part cut away has a box")
	}
}
