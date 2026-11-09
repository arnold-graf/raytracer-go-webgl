package webgpu

import (
	"math"
	"testing"
)

// rotBox is a transformed box primitive: local = R(world - t), with R a turn
// of deg degrees about y.
func rotBox(deg float64, t [3]float32, mn, mx [3]float32) GPUPrimitive {
	c, s := float32(math.Cos(deg*math.Pi/180)), float32(math.Sin(deg*math.Pi/180))
	return GPUPrimitive{
		GeoA: [4]float32{mn[0], mn[1], mn[2], 0},
		GeoB: [4]float32{mx[0], mx[1], mx[2], 0},
		Meta: [4]uint32{primBox, 0, 0, primFlagTransformed},
		Xf0:  [4]float32{c, 0, -s, t[0]},
		Xf1:  [4]float32{0, 1, 0, t[1]},
		Xf2:  [4]float32{s, 0, c, t[2]},
	}
}

// xfPoint applies a row-major object->world [12]float32.
func xfPoint(xf [12]float32, p [3]float32) [3]float32 {
	var o [3]float32
	for r := 0; r < 3; r++ {
		o[r] = xf[r*4]*p[0] + xf[r*4+1]*p[1] + xf[r*4+2]*p[2] + xf[r*4+3]
	}
	return o
}

// TestGroupRotationsTightAndPlaced: primitives sharing a rotation move into
// one structure of their own, bounded tightly in the rotated frame, and its
// instance maps those bounds back onto the primitive's true world position.
// The dynamic slot stays last, and a lone rotation stays in the static set.
func TestGroupRotationsTightAndPlaced(t *testing.T) {
	var prims []GPUPrimitive
	// A thin "wall" 4 x 2 x 0.1 per copy, rotated 45 degrees, many copies.
	const walls = 16
	for i := 0; i < walls; i++ {
		prims = append(prims, rotBox(45, [3]float32{float32(i), 0, 3}, [3]float32{0, 0, 0}, [3]float32{4, 2, 0.1}))
	}
	quarter := len(prims)
	// The same wall turned a further 90 degrees: axis-aligned in the 45
	// degree frame, so it joins that group rather than starting its own.
	prims = append(prims, rotBox(135, [3]float32{1, 0, -2}, [3]float32{0, 0, 0}, [3]float32{4, 2, 0.1}))
	square := len(prims)
	// Turned by exactly 90 degrees: tight in world space already.
	prims = append(prims, rotBox(90, [3]float32{0, 0, 0}, [3]float32{0, 0, 0}, [3]float32{1, 1, 1}))
	lone := len(prims)
	prims = append(prims, rotBox(30, [3]float32{0, 0, 0}, [3]float32{0, 0, 0}, [3]float32{1, 1, 1}))
	plain := len(prims)
	prims = append(prims, GPUPrimitive{GeoA: [4]float32{-1, -1, -1}, GeoB: [4]float32{1, 1, 1}, Meta: [4]uint32{primBox}})
	dyn := len(prims)
	prims = append(prims, GPUPrimitive{GeoA: [4]float32{5, 5, 5}, GeoB: [4]float32{6, 6, 6}, Meta: [4]uint32{primBox}})

	leaves := func(idx ...int) []AccelLeaf {
		var out []AccelLeaf
		for _, i := range idx {
			l, ok := AccelLeafFor(prims, uint32(i))
			if !ok {
				t.Fatalf("no leaf for %d", i)
			}
			out = append(out, l)
		}
		return out
	}
	var static []int
	for i := 0; i < dyn; i++ {
		static = append(static, i)
	}
	id := [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}
	pack := func() *AccelPack {
		return &AccelPack{
			Geom:      []AccelBLAS{{Leaves: leaves(static...)}, {Leaves: leaves(dyn)}},
			Blockers:  []AccelBLAS{{Leaves: leaves(static...)}, {Leaves: leaves(dyn)}},
			Instances: []AccelInstance{{Xf: id, BLAS: 0}, {Xf: id, BLAS: 1}},
			Dynamic:   true,
		}
	}
	// A threshold no group reaches changes nothing.
	if p := pack(); func() bool {
		p.GroupRotations(prims, prims, 1e9)
		return len(p.Geom) != 2 || len(p.Geom[0].Leaves) != dyn
	}() {
		t.Fatalf("a group below the surface-area threshold was split out")
	}
	// The 45 degree walls save about 23 m2 of leaf area each; the lone
	// 30 degree cube about 1.
	p := pack()
	p.GroupRotations(prims, prims, 50)

	if len(p.Geom) != 3 || len(p.Blockers) != 3 || len(p.Instances) != 3 {
		t.Fatalf("want static, one group, dynamic; got %d geom, %d blockers, %d instances", len(p.Geom), len(p.Blockers), len(p.Instances))
	}
	if last := p.Instances[2]; last.BLAS != 2 || len(p.Geom[2].Leaves) != 1 || p.Geom[2].Leaves[0].Prim != uint32(dyn) {
		t.Fatalf("dynamic slot not last: instance %+v, leaves %+v", last, p.Geom[2].Leaves)
	}
	inStatic := map[uint32]bool{}
	for _, l := range p.Geom[0].Leaves {
		inStatic[l.Prim] = true
		if l.WorldRay {
			t.Errorf("static leaf %d marked WorldRay", l.Prim)
		}
	}
	if !inStatic[uint32(lone)] || !inStatic[uint32(plain)] || !inStatic[uint32(square)] || len(p.Geom[0].Leaves) != 3 {
		t.Fatalf("static set should keep the lone rotation, the quarter-turned and the plain box, got %+v", p.Geom[0].Leaves)
	}
	g := p.Geom[1].Leaves
	if len(g) != walls+1 || p.Instances[1].BLAS != 1 {
		t.Fatalf("group: %d leaves, instance %+v", len(g), p.Instances[1])
	}
	for _, l := range g {
		if !l.WorldRay {
			t.Fatalf("group leaf %d not marked WorldRay", l.Prim)
		}
		// Tight: the frame-space box is the primitive's own 4 x 2 x 0.1,
		// with x and z swapped for the quarter-turned copy.
		want := [3]float32{4, 2, 0.1}
		if l.Prim == uint32(quarter) {
			want = [3]float32{0.1, 2, 4}
		}
		if d := [3]float32{l.Max[0] - l.Min[0], l.Max[1] - l.Min[1], l.Max[2] - l.Min[2]}; math.Abs(float64(d[0]-want[0])) > 1e-4 || math.Abs(float64(d[1]-want[1])) > 1e-4 || math.Abs(float64(d[2]-want[2])) > 1e-4 {
			t.Errorf("leaf %d extent %v, want %v", l.Prim, d, want)
		}
		// Placed: the instance maps the frame box back onto the world box
		// of the primitive (local -> world is R^T l + t).
		q := &prims[l.Prim]
		wmn, wmx := xformBounds(q, vecOf(q.GeoA), vecOf(q.GeoB))
		gmn, gmx := [3]float32{1e9, 1e9, 1e9}, [3]float32{-1e9, -1e9, -1e9}
		for c := 0; c < 8; c++ {
			pt := l.Min
			for k := 0; k < 3; k++ {
				if c&(1<<k) != 0 {
					pt[k] = l.Max[k]
				}
			}
			w := xfPoint(p.Instances[1].Xf, pt)
			for k := 0; k < 3; k++ {
				gmn[k], gmx[k] = float32(math.Min(float64(gmn[k]), float64(w[k]))), float32(math.Max(float64(gmx[k]), float64(w[k])))
			}
		}
		for k, wv := range [3][2]float64{{wmn.X, wmx.X}, {wmn.Y, wmx.Y}, {wmn.Z, wmx.Z}} {
			if math.Abs(float64(gmn[k])-wv[0]) > 1e-4 || math.Abs(float64(gmx[k])-wv[1]) > 1e-4 {
				t.Fatalf("leaf %d: instance places its box at %v..%v, primitive's world box is %v..%v", l.Prim, gmn, gmx, wmn, wmx)
			}
		}
	}
}
