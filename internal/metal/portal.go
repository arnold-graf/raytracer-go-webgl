package metal

/*
#include "metal.h"
*/
import "C"

import (
	"encoding/binary"
	"math"
	"unsafe"

	"raytracer/internal/scene"
	"raytracer/internal/scenepack"
	"raytracer/internal/vec"
)

// Live portals (plans/portals.md): the link table and the cells'
// environments, Scene.portal_n onwards in msl/scene.h, handed to the backend
// whole (mtl_portals) and copied into the scene buffer every frame.
const (
	portalBytes      = 784 // PORTAL_BYTES in metal.m
	portalRecBytes   = 48  // sizeof(PortalRec)
	cellEnvBytes     = 96  // sizeof(CellEnv)
	portalTableAt    = 16  // portals[] after portal_n, cell_n and two pads
	portalCellsAt    = portalTableAt + scene.PortalMaxCount*portalRecBytes
	portalBlockLimit = portalCellsAt + scene.CellMaxCount*cellEnvBytes
)

// featPortalBit is FEAT_PORTAL's bit in the pure feature mask (function
// constant 13, msl/types.h).
const featPortalBit = 1 << 12

// portalFeature is the FEAT_PORTAL bit for sc. Cells exist only with portals
// (packPortals), so the one bit covers both.
func portalFeature(sc *scene.Scene) uint32 {
	if sc != nil && len(sc.Portals) > 0 {
		return featPortalBit
	}
	return 0
}

func init() {
	if portalBlockLimit != portalBytes {
		panic("metal: portal block layout does not add up to PORTAL_BYTES")
	}
}

// portalState is the block as last handed to the backend.
type portalState struct {
	last [portalBytes]byte
	have bool
}

// portalFrame packs sc's portals and cells for the next frame. Cheap, and
// only sent when it changed (a scene load).
func (r *Renderer) portalFrame(sc *scene.Scene) {
	var buf [portalBytes]byte
	if sc != nil {
		packPortals(buf[:], sc)
	}
	if r.portals.have && buf == r.portals.last {
		return
	}
	if buf == ([portalBytes]byte{}) {
		C.mtl_portals(r.b, nil, 0)
	} else {
		C.mtl_portals(r.b, unsafe.Pointer(&buf[0]), C.int(portalBytes))
	}
	r.portals.last, r.portals.have = buf, true
}

// packPortals writes sc's portal links and cell environments as
// msl/scene.h lays them out. A scene without portals packs all zeros.
func packPortals(buf []byte, sc *scene.Scene) {
	n := min(len(sc.Portals), scene.PortalMaxCount)
	cells := min(len(sc.Cells), scene.CellMaxCount)
	if n == 0 {
		return
	}
	le := binary.LittleEndian
	le.PutUint32(buf[0:], uint32(n))
	le.PutUint32(buf[4:], uint32(cells))
	f32 := func(o int, v float64) { le.PutUint32(buf[o:], math.Float32bits(float32(v))) }
	vec4 := func(o int, v vec.V, w float64) {
		f32(o, v.X)
		f32(o+4, v.Y)
		f32(o+8, v.Z)
		f32(o+12, w)
	}
	for i := 0; i < n; i++ {
		o := portalTableAt + i*portalRecBytes
		xf := sc.Portals[i].ToLink
		m := xf.Fwd()
		t := xf.Translation()
		vec4(o, vec.New(m[0], m[1], m[2]), t.X)
		vec4(o+16, vec.New(m[3], m[4], m[5]), t.Y)
		vec4(o+32, vec.New(m[6], m[7], m[8]), t.Z)
	}
	for i := 0; i < cells; i++ {
		o := portalCellsAt + i*cellEnvBytes
		c := sc.Cells[i]
		e := scenepack.EnvGPUFor(c.Env)
		// The slab's open ends: +-inf survive the trip through float32.
		f32(o, c.Min.X)
		f32(o+4, c.Max.X)
		vec4(o+16, e.AmbientSky, 0)
		vec4(o+32, e.AmbientGround, 0)
		vec4(o+48, e.BodyDir, 0)
		vec4(o+64, e.BodyColor, 0)
		le.PutUint32(buf[o+80:], uint32(e.Sky))
		if e.BodyEnabled {
			le.PutUint32(buf[o+84:], 1)
		}
		le.PutUint32(buf[o+88:], math.Float32bits(e.BodyCosRadius))
		le.PutUint32(buf[o+92:], math.Float32bits(e.BodyGlow))
	}
}
