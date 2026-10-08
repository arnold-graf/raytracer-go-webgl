package metal

/*
#include "metal.h"
*/
import "C"

import (
	"math"
	"os"
	"strconv"
	"unsafe"

	"raytracer/internal/camera"
	"raytracer/internal/webgpu"
)

// Shadow visibility reuse (plans/shadow-visibility-reuse.md): each pixel's
// primary-hit shadow rays are carried to the next frame and reused wherever
// nothing they depend on changed. The shader half is in msl/shade.h (sv_*);
// this half tells it what changed.
//
// RT_SHADOW_REUSE=0 turns it off. RT_SHADOW_REUSE_N sets how often every tile
// re-traces regardless, in frames (8 by default, at most 16, 0 never): the
// bound on how long anything the invalidation misses can stay wrong.
// RT_SHADOW_REUSE_SECONDARY=0 keeps it to the pixel's own hit, leaving its
// first reflected or refracted diffuse hit tracing every frame.

// svState is the reuse's per-frame bookkeeping on the Go side.
type svState struct {
	prevCam  [16]float32
	havePrev bool
	// Set by syncAccel for the frame being packed: the blocker geometry was
	// replaced in a way that cannot be compared leaf by leaf, or the boxes
	// swept by the blockers that moved.
	reset bool
	dyn   []svBox
}

type svBox struct{ min, max [3]float32 }

func svEnabled() bool { return os.Getenv("RT_SHADOW_REUSE") != "0" }

func svSecondary() bool { return os.Getenv("RT_SHADOW_REUSE_SECONDARY") != "0" }

func svRefresh() uint32 {
	if n, err := strconv.Atoi(os.Getenv("RT_SHADOW_REUSE_N")); err == nil && n >= 0 {
		return uint32(n)
	}
	return 8
}

// svNoteAccel compares the blocker structures about to be uploaded with last
// frame's. Called by syncAccel only when something changed.
func (r *Renderer) svNoteAccel(p *webgpu.AccelPack, replaced bool) {
	if replaced {
		r.sv.reset = true
		return
	}
	moved, ok := svMoved(r.lastAcc, p)
	if !ok {
		r.sv.reset = true
		return
	}
	r.sv.dyn = svMerge(moved, int(C.SV_DYN_MAX))
}

// svMoved returns, for every static or dynamic-body blocker leaf whose bounds
// changed, the box covering both its old and new bounds: a shadow ray that
// crosses neither cannot have changed its answer. False when the two packs differ in a way
// this cannot place in the world -- different shapes, a moved placement, a
// changed template -- which the caller answers by dropping every answer.
func svMoved(o, p *webgpu.AccelPack) ([]svBox, bool) {
	if o == nil || o.Dynamic != p.Dynamic || len(o.Blockers) != len(p.Blockers) || len(o.Instances) != len(p.Instances) {
		return nil, false
	}
	for i := range p.Instances {
		if o.Instances[i] != p.Instances[i] {
			return nil, false
		}
	}
	for s := range p.Blockers {
		if len(o.Blockers[s].Leaves) != len(p.Blockers[s].Leaves) {
			return nil, false
		}
	}
	// Leaves that may move: the static set's, and with a split pack the
	// dynamic bodies' (the last). Templates must be unchanged.
	dyn := -1
	if p.Dynamic {
		dyn = len(p.Blockers) - 1
	}
	for s := 1; s < len(p.Blockers); s++ {
		if s == dyn {
			continue
		}
		for i, l := range p.Blockers[s].Leaves {
			if o.Blockers[s].Leaves[i] != l {
				return nil, false
			}
		}
	}
	var out []svBox
	moved := func(ol, nl []webgpu.AccelLeaf) {
		if len(nl) > 0 && &ol[0] == &nl[0] {
			return // the same leaves, carried over unchanged (refitDynamic)
		}
		for i, l := range nl {
			old := ol[i]
			if old == l {
				continue
			}
			var b svBox
			for k := 0; k < 3; k++ {
				b.min[k] = min(old.Min[k], l.Min[k])
				b.max[k] = max(old.Max[k], l.Max[k])
			}
			out = append(out, b)
		}
	}
	moved(o.Blockers[0].Leaves, p.Blockers[0].Leaves)
	if dyn > 0 {
		moved(o.Blockers[dyn].Leaves, p.Blockers[dyn].Leaves)
	}
	return out, true
}

// svMerge unions neighbouring boxes until at most n are left, each time the
// pair whose union adds the least surface. Leaves come in tree order, so
// neighbours in the list are neighbours in space, and the boxes of one moving
// body merge with each other first.
func svMerge(bs []svBox, n int) []svBox {
	area := func(b svBox) float64 {
		dx := float64(b.max[0] - b.min[0])
		dy := float64(b.max[1] - b.min[1])
		dz := float64(b.max[2] - b.min[2])
		return dx*dy + dy*dz + dz*dx
	}
	union := func(a, b svBox) svBox {
		for k := 0; k < 3; k++ {
			a.min[k] = min(a.min[k], b.min[k])
			a.max[k] = max(a.max[k], b.max[k])
		}
		return a
	}
	for len(bs) > n {
		best, cost := 0, math.Inf(1)
		for i := 0; i+1 < len(bs); i++ {
			if c := area(union(bs[i], bs[i+1])) - area(bs[i]) - area(bs[i+1]); c < cost {
				best, cost = i, c
			}
		}
		bs[best] = union(bs[best], bs[best+1])
		bs = append(bs[:best+1], bs[best+2:]...)
	}
	return bs
}

// svFrame hands the frame about to be submitted its previous camera, reset
// and moved boxes, and gates sv_edges.
func (r *Renderer) svFrame(cam *camera.Camera, enabled []C.int) {
	on := svEnabled()
	fwd, right, up := cam.Basis()
	cur := [16]float32{
		float32(cam.Pos.X), float32(cam.Pos.Y), float32(cam.Pos.Z), 0,
		float32(fwd.X), float32(fwd.Y), float32(fwd.Z), 0,
		float32(right.X), float32(right.Y), float32(right.Z), 0,
		float32(up.X), float32(up.Y), float32(up.Z), 0,
	}
	prev := r.sv.prevCam
	if !r.sv.havePrev {
		prev = cur
	}
	r.sv.prevCam, r.sv.havePrev = cur, true
	// Padded: a ray grazing a moved blocker's old or new face counts.
	const pad = 1e-3
	dyn := make([]float32, 0, len(r.sv.dyn)*8)
	for _, b := range r.sv.dyn {
		dyn = append(dyn, b.min[0]-pad, b.min[1]-pad, b.min[2]-pad, 0, b.max[0]+pad, b.max[1]+pad, b.max[2]+pad, 0)
	}
	var dp *C.float
	if len(dyn) > 0 {
		dp = (*C.float)(unsafe.Pointer(&dyn[0]))
	}
	reset, flag := C.int(0), C.int(0)
	if r.sv.reset {
		reset = 1
	}
	if on {
		// Bit 0: the own-hit record. Bit 1: the secondary-hit record.
		flag = 1
		if svSecondary() {
			flag = 3
		}
		enabled[chainIndex(chainPure, "sv_edges")] = 1
	}
	C.mtl_sv_frame(r.b, flag, reset, (*C.float)(unsafe.Pointer(&prev[0])), C.uint32_t(svRefresh()),
		dp, C.int(len(r.sv.dyn)))
	r.sv.reset = false
	r.sv.dyn = nil
}
