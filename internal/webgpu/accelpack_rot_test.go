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

func plainBox(mn, mx [3]float32) GPUPrimitive {
	return GPUPrimitive{GeoA: [4]float32{mn[0], mn[1], mn[2]}, GeoB: [4]float32{mx[0], mx[1], mx[2]}, Meta: [4]uint32{primBox}}
}

// rotScene packs prims as the static set plus one dynamic primitive (the last),
// the shape AccelPackSplit gives GroupRotations.
func rotScene(t *testing.T, prims []GPUPrimitive) *AccelPack {
	t.Helper()
	var static []AccelLeaf
	for i := 0; i < len(prims)-1; i++ {
		l, ok := AccelLeafFor(prims, uint32(i))
		if !ok {
			t.Fatalf("no leaf for %d", i)
		}
		static = append(static, l)
	}
	dyn, _ := AccelLeafFor(prims, uint32(len(prims)-1))
	id := [12]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}
	return &AccelPack{
		Geom:      []AccelBLAS{{Leaves: static}, {Leaves: []AccelLeaf{dyn}}},
		Blockers:  []AccelBLAS{{Leaves: append([]AccelLeaf(nil), static...)}, {Leaves: []AccelLeaf{dyn}}},
		Instances: []AccelInstance{{Xf: id, BLAS: 0}, {Xf: id, BLAS: 1}},
		Dynamic:   true,
	}
}

// checkPlaced: every leaf of structure slot, carried to the world by the
// instance that places it, contains its primitive's true world corners -- the
// one property every frame choice must keep, or a ray misses geometry.
func checkPlaced(t *testing.T, p *AccelPack, prims []GPUPrimitive, slot int) {
	t.Helper()
	var xf [12]float32
	found := false
	for _, in := range p.Instances {
		if int(in.BLAS) == slot {
			xf, found = in.Xf, true
		}
	}
	if !found {
		t.Fatalf("no instance places structure %d", slot)
	}
	for _, set := range [][]AccelLeaf{p.Geom[slot].Leaves, p.Blockers[slot].Leaves} {
		for _, l := range set {
			q := &prims[l.Prim]
			for c := 0; c < 8; c++ {
				lc := vecOf(q.GeoA)
				if c&1 != 0 {
					lc.X = float64(q.GeoB[0])
				}
				if c&2 != 0 {
					lc.Y = float64(q.GeoB[1])
				}
				if c&4 != 0 {
					lc.Z = float64(q.GeoB[2])
				}
				w := lc
				if q.Meta[3]&primFlagTransformed != 0 {
					w = xfToWorld(q, lc)
				}
				// Into the frame: the inverse of the instance's rotation,
				// its transpose.
				for k := 0; k < 3; k++ {
					o := float64(xf[0*4+k])*w.X + float64(xf[1*4+k])*w.Y + float64(xf[2*4+k])*w.Z
					if o < float64(l.Min[k])-1e-4 || o > float64(l.Max[k])+1e-4 {
						t.Fatalf("prim %d corner %d at %.4f on axis %d, outside its box %v..%v in structure %d", l.Prim, c, o, k, l.Min, l.Max, slot)
					}
				}
			}
		}
	}
}

func rotRows(q *GPUPrimitive) [3][3]float32 {
	return [3][3]float32{
		{q.Xf0[0], q.Xf0[1], q.Xf0[2]},
		{q.Xf1[0], q.Xf1[1], q.Xf1[2]},
		{q.Xf2[0], q.Xf2[1], q.Xf2[2]},
	}
}

// TestGroupRotationsRotatedHouse: rotated walls dominate, so the static
// structure is built in their frame -- one structure, the plain boxes in it
// too -- with the walls (and a quarter-turned copy) exactly tight there.
func TestGroupRotationsRotatedHouse(t *testing.T) {
	var prims []GPUPrimitive
	const walls = 16
	for i := 0; i < walls; i++ {
		prims = append(prims, rotBox(45, [3]float32{float32(i), 0, 3}, [3]float32{0, 0, 0}, [3]float32{4, 2, 0.1}))
	}
	quarter := len(prims)
	prims = append(prims, rotBox(135, [3]float32{1, 0, -2}, [3]float32{0, 0, 0}, [3]float32{4, 2, 0.1}))
	prims = append(prims, rotBox(30, [3]float32{0, 0, 0}, [3]float32{0, 0, 0}, [3]float32{1, 1, 1}))
	prims = append(prims, plainBox([3]float32{-1, -1, -1}, [3]float32{1, 1, 1}))
	prims = append(prims, plainBox([3]float32{5, 5, 5}, [3]float32{6, 6, 6})) // dynamic

	// A threshold no class reaches changes nothing.
	p := rotScene(t, prims)
	p.GroupRotations(prims, prims, 1e9)
	if len(p.Geom) != 2 || p.Instances[0].Xf != frameXf([3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}) {
		t.Fatalf("below the threshold the pack changed: %d structures, instance 0 %v", len(p.Geom), p.Instances[0].Xf)
	}

	p = rotScene(t, prims)
	p.GroupRotations(prims, prims, 50)
	if len(p.Geom) != 2 || len(p.Instances) != 2 {
		t.Fatalf("want one static structure in the walls' frame plus the dynamic one, got %d structures", len(p.Geom))
	}
	if last := p.Instances[1]; last.BLAS != 1 || len(p.Geom[1].Leaves) != 1 || p.Geom[1].Leaves[0].Prim != uint32(len(prims)-1) {
		t.Fatalf("dynamic slot not last: %+v", last)
	}
	if got, want := p.Instances[0].Xf, frameXf(rotRows(&prims[0])); got != want {
		t.Fatalf("static instance %v, want the walls' frame %v", got, want)
	}
	if len(p.Geom[0].Leaves) != len(prims)-1 {
		t.Fatalf("static structure has %d leaves, want all %d", len(p.Geom[0].Leaves), len(prims)-1)
	}
	for _, l := range p.Geom[0].Leaves {
		if !l.WorldRay {
			t.Fatalf("leaf %d in a rotated frame not marked WorldRay", l.Prim)
		}
		if int(l.Prim) > quarter {
			continue
		}
		want := [3]float32{4, 2, 0.1}
		if l.Prim == uint32(quarter) {
			want = [3]float32{0.1, 2, 4}
		}
		if d := [3]float32{l.Max[0] - l.Min[0], l.Max[1] - l.Min[1], l.Max[2] - l.Min[2]}; math.Abs(float64(d[0]-want[0])) > 1e-4 || math.Abs(float64(d[1]-want[1])) > 1e-4 || math.Abs(float64(d[2]-want[2])) > 1e-4 {
			t.Errorf("leaf %d extent %v, want %v", l.Prim, d, want)
		}
	}
	checkPlaced(t, p, prims, 0)
}

// TestGroupRotationsWorldDominates: a large world-aligned field with a few
// rotated walls keeps the world frame for the static structure, and the walls
// stay in it -- no second structure -- placed where they are.
func TestGroupRotationsWorldDominates(t *testing.T) {
	var prims []GPUPrimitive
	for i := 0; i < 400; i++ {
		x := float32(i%20) * 10
		z := float32(i/20) * 10
		prims = append(prims, plainBox([3]float32{x, 0, z}, [3]float32{x + 8, 3, z + 0.2}))
	}
	for i := 0; i < 16; i++ {
		prims = append(prims, rotBox(45, [3]float32{float32(i), 0, 3}, [3]float32{0, 0, 0}, [3]float32{4, 2, 0.1}))
	}
	prims = append(prims, plainBox([3]float32{5, 5, 5}, [3]float32{6, 6, 6})) // dynamic

	// 50: the walls' frame is a candidate (they save ~370 m2) but loses to
	// the world's. 1000: it is not even a candidate.
	for _, threshold := range []float64{50, 1000} {
		p := rotScene(t, prims)
		p.GroupRotations(prims, prims, threshold)
		if p.Instances[0].Xf != frameXf([3][3]float32{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}) {
			t.Fatalf("threshold %v: static instance turned (%v); the world frame bounds this scene tighter", threshold, p.Instances[0].Xf)
		}
		if len(p.Geom) != 2 || len(p.Geom[0].Leaves) != len(prims)-1 {
			t.Fatalf("threshold %v: %d structures, %d static leaves; want 2 and %d", threshold, len(p.Geom), len(p.Geom[0].Leaves), len(prims)-1)
		}
		checkPlaced(t, p, prims, 0)
	}
}
