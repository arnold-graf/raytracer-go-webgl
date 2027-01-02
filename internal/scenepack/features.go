package scenepack

import (
	"fmt"
	"strings"
)

// Features says which optional tracer paths a scene can reach. A false field
// means the scene contains none of that feature, so the renderer may compile
// its FEAT_* function constant (internal/metal/msl/types.h) to false and drop
// the guarded code.
//
// This is a performance-only transform: every guarded path is already skipped at
// runtime by a `count == 0` loop bound or an unreachable dispatch arm, so
// removing it cannot change any pixel. What it does change is register
// allocation, which is global to the megakernel — terrain marching in
// particular holds a large live working set that costs occupancy on every ray in
// every scene, including the ones with no terrain at all.
//
// RAYTRACER_NO_SHADER_SPECIALIZE=1 keeps everything compiled in, for comparing
// frames when a specialized build is suspect.
type Features struct {
	Terrain  bool
	Water    bool
	Campfire bool
	Arch     bool // a box or a hole with an arched top
	Broken   bool // a broken or chipped box
	// Prim is indexed by primitive kind (primSphere..primLens): true when the
	// scene packs at least one of that kind, in prims or blockers.
	Prim [PrimKindCount]bool
}

// PrimKindCount is the number of primitive kinds, matching PRIM_SPHERE..PRIM_LENS.
const PrimKindCount = 8

// AllFeatures is the generic shader: nothing stripped.
func AllFeatures() Features {
	f := Features{Terrain: true, Water: true, Campfire: true, Arch: true, Broken: true}
	for i := range f.Prim {
		f.Prim[i] = true
	}
	return f
}

// Describe renders a short human-readable summary for logs and profiling output.
func (f Features) Describe() string {
	var off []string
	if !f.Terrain {
		off = append(off, "terrain")
	}
	if !f.Water {
		off = append(off, "water")
	}
	if !f.Campfire {
		off = append(off, "campfire")
	}
	if !f.Arch {
		off = append(off, "arches")
	}
	if !f.Broken {
		off = append(off, "ruins")
	}
	kinds := 0
	for _, on := range f.Prim {
		if !on {
			kinds++
		}
	}
	if kinds > 0 {
		off = append(off, fmt.Sprintf("%d prim kinds", kinds))
	}
	if len(off) == 0 {
		return "full"
	}
	return "without " + strings.Join(off, "/")
}
