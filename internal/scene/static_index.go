package scene

import (
	"iter"
	"math"
	"sync"

	"raytracer/internal/vec"
)

// The static index finds the primitives near a point: NPCs probe the ground,
// walls and lines of sight many times a frame, and a level has tens of
// thousands of primitives. It is a grid of columns over XZ holding everything
// that belongs to no DynamicBody, built on first use and again when the
// scene's structure changes (Generation).

const (
	staticCell = 2.0 // m
	// staticPad widens every primitive's bounds, so a column also answers for
	// a body that reaches this far past it.
	staticPad = 1.0
	// A primitive over more columns than this is kept aside and always tested.
	staticWideCells = 1024
	staticRayMax    = 64.0 // m; longer rays test everything
)

const (
	primSpheres = iota
	primBoxes
	primCylinders
	primCones
	primKinds
)

// primSet is some of the scene's primitives, by kind: those listed, or the
// first n.
type primSet struct {
	list [primKinds][]int32
	n    [primKinds]int
}

type primSets []*primSet

// each yields the indices of one kind. Sets may overlap.
func (ps primSets) each(kind int) iter.Seq[int] {
	return func(yield func(int) bool) {
		for _, p := range ps {
			for i := 0; i < p.n[kind]; i++ {
				if !yield(i) {
					return
				}
			}
			for _, i := range p.list[kind] {
				if !yield(int(i)) {
					return
				}
			}
		}
	}
}

func (s *Scene) allPrims() primSets {
	return primSets{{n: s.primCounts()}}
}

func (s *Scene) primCounts() [primKinds]int {
	return [primKinds]int{len(s.Spheres), len(s.Boxes), len(s.Cylinders), len(s.Cones)}
}

type staticIndex struct {
	gen    uint64
	counts [primKinds]int
	bodies int

	cells     map[[2]int32]*primSet
	wide, all *primSet
}

// staticMu guards Scene.statics: paths are planned in the background.
var staticMu sync.Mutex

func (s *Scene) staticPrims() *staticIndex {
	staticMu.Lock()
	defer staticMu.Unlock()
	if x := s.statics; x != nil && x.gen == s.gen && x.counts == s.primCounts() && x.bodies == len(s.DynamicBodies) {
		return x
	}
	s.statics = s.buildStaticIndex()
	return s.statics
}

func (s *Scene) allStatics() primSets { return primSets{s.staticPrims().all} }

// staticsAt returns the static primitives within staticPad of the column over
// (x, z), and some further off.
func (s *Scene) staticsAt(x, z float64) primSets {
	ix := s.staticPrims()
	sets := primSets{ix.wide}
	if c := ix.cells[staticCellAt(x, z)]; c != nil {
		sets = append(sets, c)
	}
	return sets
}

// staticsAlong returns the static primitives the ray could meet.
func (s *Scene) staticsAlong(ray vec.Ray, maxDist float64) primSets {
	if s == nil {
		return nil
	}
	ix := s.staticPrims()
	if maxDist > staticRayMax {
		return primSets{ix.all}
	}
	d := ray.Dir.Normalize()
	sets := primSets{ix.wide}
	var last [2]int32
	// Steps of staticPad: no part of the ray is further than that from a step.
	n := int(math.Ceil(maxDist * math.Hypot(d.X, d.Z) / staticPad))
	for i := 0; i <= n; i++ {
		t := 0.0
		if n > 0 {
			t = maxDist * float64(i) / float64(n)
		}
		at := staticCellAt(ray.Origin.X+d.X*t, ray.Origin.Z+d.Z*t)
		if i > 0 && at == last {
			continue
		}
		last = at
		if c := ix.cells[at]; c != nil {
			sets = append(sets, c)
		}
	}
	return sets
}

func staticCellAt(x, z float64) [2]int32 {
	return [2]int32{int32(math.Floor(x / staticCell)), int32(math.Floor(z / staticCell))}
}

func (s *Scene) buildStaticIndex() *staticIndex {
	ix := &staticIndex{
		gen: s.gen, counts: s.primCounts(), bodies: len(s.DynamicBodies),
		cells: map[[2]int32]*primSet{}, wide: &primSet{}, all: &primSet{},
	}
	var moving [primKinds][]bool
	for k, n := range ix.counts {
		moving[k] = make([]bool, n)
	}
	for _, db := range s.DynamicBodies {
		for k, span := range [primKinds][2]int{primSpheres: db.Spheres, primBoxes: db.Boxes, primCylinders: db.Cylinders} {
			for i := max(0, span[0]); i < min(span[1], len(moving[k])); i++ {
				moving[k][i] = true
			}
		}
	}
	add := func(kind, i int, mn, mx vec.V) {
		if moving[kind][i] {
			return
		}
		ix.all.list[kind] = append(ix.all.list[kind], int32(i))
		lo := staticCellAt(mn.X-staticPad, mn.Z-staticPad)
		hi := staticCellAt(mx.X+staticPad, mx.Z+staticPad)
		if (float64(hi[0])-float64(lo[0])+1)*(float64(hi[1])-float64(lo[1])+1) > staticWideCells {
			ix.wide.list[kind] = append(ix.wide.list[kind], int32(i))
			return
		}
		for cx := lo[0]; cx <= hi[0]; cx++ {
			for cz := lo[1]; cz <= hi[1]; cz++ {
				at := [2]int32{cx, cz}
				c := ix.cells[at]
				if c == nil {
					c = &primSet{}
					ix.cells[at] = c
				}
				c.list[kind] = append(c.list[kind], int32(i))
			}
		}
	}
	for i := range s.Spheres {
		mn, mx := s.Spheres[i].WorldBounds()
		add(primSpheres, i, mn, mx)
	}
	for i := range s.Boxes {
		mn, mx := s.Boxes[i].WorldBounds()
		add(primBoxes, i, mn, mx)
	}
	for i := range s.Cylinders {
		mn, mx := s.Cylinders[i].WorldBounds()
		add(primCylinders, i, mn, mx)
	}
	for i := range s.Cones {
		mn, mx := s.Cones[i].WorldBounds()
		add(primCones, i, mn, mx)
	}
	return ix
}
