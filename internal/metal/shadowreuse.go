package metal

/*
#include "metal.h"
*/
import "C"

import (
	"container/heap"
	"math"
	"os"
	"strconv"
	"unsafe"

	"raytracer/internal/camera"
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
	// light: one of them is large enough to change the light the bounce
	// gathers (fxqPairMin), so the paired replay runs.
	light bool
}

// fxqPairMin is the longest side, in metres, from which a moved blocker counts
// as changing the scene's light: a door does, a walking person's arm does not.
// Bounce rays skip moving bodies (dynfade.go), so all a small one changes is
// its own thin shadow as the bounce sees it, which fxq_grad still samples.
// RT_FXQ_PAIR_MIN overrides it; 0 counts every blocker.
const fxqPairMin = 1.2

func (b svBox) longest() float32 {
	return max(b.max[0]-b.min[0], b.max[1]-b.min[1], b.max[2]-b.min[2])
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

// svMerge unions neighbouring boxes until at most n are left, each time the
// pair whose union adds the least surface. Leaves come in tree order, so
// neighbours in the list are neighbours in space, and the boxes of one moving
// body merge with each other first.
func svMerge(bs []svBox, n int) []svBox {
	if len(bs) <= n {
		return bs
	}
	if len(bs) > svGroupOver {
		bs = svGroup(bs)
	}
	// next and prev link the boxes still standing; stamp dates a box, so a
	// queued pair one of whose boxes has grown since is known to be stale.
	next, prev := make([]int32, len(bs)), make([]int32, len(bs))
	stamp := make([]int32, len(bs))
	q := make(svPairs, 0, 2*len(bs))
	pair := func(i, j int32) svPair {
		c := svArea(svUnion(bs[i], bs[j])) - svArea(bs[i]) - svArea(bs[j])
		return svPair{cost: c, i: i, j: j, si: stamp[i], sj: stamp[j]}
	}
	for i := range bs {
		next[i], prev[i] = int32(i+1), int32(i-1)
		if i+1 < len(bs) {
			q = append(q, pair(int32(i), int32(i+1)))
		}
	}
	heap.Init(&q)
	for left := len(bs); left > n; {
		p := heap.Pop(&q).(svPair)
		if stamp[p.i] != p.si || stamp[p.j] != p.sj {
			continue
		}
		left--
		bs[p.i] = svUnion(bs[p.i], bs[p.j])
		stamp[p.i]++
		stamp[p.j] = -1 // gone
		next[p.i] = next[p.j]
		if k := next[p.i]; int(k) < len(bs) {
			prev[k] = p.i
			heap.Push(&q, pair(p.i, k))
		}
		if k := prev[p.i]; k >= 0 {
			heap.Push(&q, pair(k, p.i))
		}
	}
	out := bs[:0]
	for i := range bs {
		if stamp[i] >= 0 {
			out = append(out, bs[i])
		}
	}
	return out
}

// svGroup unions the boxes whose centres share a cell of 1 m, in the order the
// cells first appear. A crowd sweeps thousands of boxes a frame, and this
// takes them to a few per person before the careful merge.
func svGroup(bs []svBox) []svBox {
	at := make(map[[3]int32]int, 256)
	out := make([]svBox, 0, 256)
	for _, b := range bs {
		var cell [3]int32
		for k := range cell {
			cell[k] = int32(math.Floor(float64(b.min[k]+b.max[k]) / 2))
		}
		if i, ok := at[cell]; ok {
			out[i] = svUnion(out[i], b)
		} else {
			at[cell] = len(out)
			out = append(out, b)
		}
	}
	return out
}

const svGroupOver = 512

func svArea(b svBox) float64 {
	dx := float64(b.max[0] - b.min[0])
	dy := float64(b.max[1] - b.min[1])
	dz := float64(b.max[2] - b.min[2])
	return dx*dy + dy*dz + dz*dx
}

func svUnion(a, b svBox) svBox {
	for k := 0; k < 3; k++ {
		a.min[k] = min(a.min[k], b.min[k])
		a.max[k] = max(a.max[k], b.max[k])
	}
	return a
}

// svPair is two neighbouring boxes and the surface their union would add.
type svPair struct {
	cost         float64
	i, j, si, sj int32
}

// svPairs is a heap of them, cheapest first, earlier in the list on a tie.
type svPairs []svPair

func (q svPairs) Len() int { return len(q) }
func (q svPairs) Less(a, b int) bool {
	return q[a].cost < q[b].cost || q[a].cost == q[b].cost && q[a].i < q[b].i
}
func (q svPairs) Swap(a, b int) { q[a], q[b] = q[b], q[a] }
func (q *svPairs) Push(x any)   { *q = append(*q, x.(svPair)) }
func (q *svPairs) Pop() any {
	old := *q
	p := old[len(old)-1]
	*q = old[:len(old)-1]
	return p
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
		enabled[chainIndex(chain, "sv_edges")] = 1
	}
	C.mtl_sv_frame(r.b, flag, reset, (*C.float)(unsafe.Pointer(&prev[0])), C.uint32_t(svRefresh()),
		dp, C.int(len(r.sv.dyn)))
	r.sv.reset = false
	r.sv.dyn = nil
}
