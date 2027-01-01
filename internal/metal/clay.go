package metal

/*
#include "metal.h"
*/
import "C"

import (
	"encoding/binary"
	"math"
	"os"
	"unsafe"

	"raytracer/internal/clay"
	"raytracer/internal/scene"
)

// clayBytes is sizeof(ClayFace) in msl/clay_decl.h.
const clayBytes = 4736

// featClayBit is FEAT_CLAY's bit in the pure feature mask (function constant
// 12, msl/types.h).
const featClayBit = 1 << 11

// clayState is the face as last handed to the backend, to tell a changed pose
// from a held one.
type clayState struct {
	last [clayBytes]byte
	have bool
	// changed: this frame's face differs from last frame's, so the caches that
	// assume a still scene (shadow reuse, AA tap reuse) must not trust it.
	changed bool
}

// RT_CLAY: 0 drops the face, noshadow keeps it but stops it casting shadows
// (both for measuring what it costs; gpuprof -ab-env RT_CLAY=0,1,noshadow).
func clayEnabled() bool { return os.Getenv("RT_CLAY") != "0" }

func clayNoShadow() bool { return os.Getenv("RT_CLAY") == "noshadow" }

// clayFrame packs sc's [clay_face] into Scene.clay for the next frame.
// Called once a frame, after syncAccel (which sets this frame's moved-blocker
// boxes) and before anything reads them. A changed pose adds the face's world
// box to those boxes, as a moving blocker's would be, so shadow reuse retraces
// rays through it.
func (r *Renderer) clayFrame(sc *scene.Scene) {
	var buf [clayBytes]byte
	cf := (*scene.ClayFace)(nil)
	if sc != nil && clayEnabled() {
		cf = sc.ClayFace
	}
	var lo, hi [3]float32
	if cf != nil {
		lo, hi = packClay(buf[:], cf)
	}
	r.clay.changed = r.clay.have && buf != r.clay.last
	if !r.clay.have || r.clay.changed {
		if cf == nil {
			C.mtl_clay(r.b, nil, 0)
		} else {
			C.mtl_clay(r.b, unsafe.Pointer(&buf[0]), C.int(clayBytes))
		}
	}
	if r.clay.changed && cf != nil {
		r.sv.dyn = append(r.sv.dyn, svBox{min: lo, max: hi})
		r.sv.light = true
		if len(r.sv.dyn) > int(C.SV_DYN_MAX) {
			r.sv.dyn = svMerge(r.sv.dyn, int(C.SV_DYN_MAX))
		}
	}
	r.clay.last, r.clay.have = buf, true
}

// clayFeature is the FEAT_CLAY bit for sc.
func clayFeature(sc *scene.Scene) uint32 {
	if sc != nil && sc.ClayFace != nil && clayEnabled() {
		return featClayBit
	}
	return 0
}

// packClay writes cf as msl/clay_decl.h's ClayFace and returns the face's
// world-space bounding box. The face model is evaluated here, from the
// frame's weights. Without a model the face is off.
//
// Head space reaches the world through M = T(Pos) * S(Scale) * Ry(Yaw) * Head.
// The shader gets M's inverse (w2h) and, for normals, the inverse transpose of
// its linear part, which is w2h's linear part transposed.
func packClay(buf []byte, cf *scene.ClayFace) (lo, hi [3]float32) {
	// head -> world, row-major 3x4.
	var head [3][4]float64
	for c := 0; c < 4; c++ {
		for row := 0; row < 3; row++ {
			head[row][c] = float64(cf.Frame.Head[c*4+row])
		}
	}
	cy, sy := math.Cos(cf.Yaw), math.Sin(cf.Yaw)
	ry := [3][3]float64{{cy, 0, sy}, {0, 1, 0}, {-sy, 0, cy}}
	s := cf.Scale
	pos := [3]float64{cf.Pos.X, cf.Pos.Y, cf.Pos.Z}
	var m [3][4]float64
	for row := 0; row < 3; row++ {
		for c := 0; c < 4; c++ {
			v := 0.0
			for k := 0; k < 3; k++ {
				v += ry[row][k] * head[k][c]
			}
			m[row][c] = s * v
		}
		m[row][3] += pos[row]
	}
	// w2h = M^-1: the linear part inverted, the translation carried through.
	a := inv3([3][3]float64{
		{m[0][0], m[0][1], m[0][2]},
		{m[1][0], m[1][1], m[1][2]},
		{m[2][0], m[2][1], m[2][2]},
	})
	var w2h [3][4]float64
	for row := 0; row < 3; row++ {
		t := 0.0
		for k := 0; k < 3; k++ {
			w2h[row][k] = a[row][k]
			t += a[row][k] * m[k][3]
		}
		w2h[row][3] = -t
	}

	o := 0
	f32 := func(v float64) {
		binary.LittleEndian.PutUint32(buf[o:], math.Float32bits(float32(v)))
		o += 4
	}
	u32 := func(v uint32) {
		binary.LittleEndian.PutUint32(buf[o:], v)
		o += 4
	}
	for row := 0; row < 3; row++ {
		for c := 0; c < 4; c++ {
			f32(w2h[row][c])
		}
	}
	// h2w rows for normals: (A^-1)^T = rows are the columns of w2h's linear part.
	for row := 0; row < 3; row++ {
		f32(w2h[0][row])
		f32(w2h[1][row])
		f32(w2h[2][row])
		f32(0)
	}
	var ev *clay.Eval
	if cf.Model != nil {
		ev = cf.Model.Evaluate(&cf.Frame.Weights)
	}
	var b [3]float32
	if ev != nil {
		b = ev.Bounds
	}
	f32(float64(b[0]))
	f32(float64(b[1]))
	f32(float64(b[2]))
	f32(s)
	f32(cf.Albedo.X)
	f32(cf.Albedo.Y)
	f32(cf.Albedo.Z)
	f32(cf.Softness)
	f32(cf.Specular)
	f32(cf.Shininess)
	f32(float64(cf.Frame.Exposure))
	if clayNoShadow() {
		f32(1)
	} else {
		f32(0)
	}
	on, nparts := uint32(0), 0
	if ev != nil && len(ev.Parts) > 0 {
		on, nparts = 1, min(len(ev.Parts), clay.MaxParts)
	}
	u32(on)
	u32(cf.Frame.HeldFrameIndex)
	u32(cf.Frame.MouthKeypose)
	u32(cf.Frame.BoilSeed)
	u32(uint32(nparts))
	u32(0)
	u32(0)
	u32(0)
	for i := 0; i < clay.MaxMaterials; i++ {
		var c [3]float32
		if ev != nil {
			c = ev.Palette[i]
		}
		f32(float64(c[0]))
		f32(float64(c[1]))
		f32(float64(c[2]))
		f32(0)
	}
	for i := 0; i < clay.MaxMaterials; i++ {
		// reflect, specular, shininess, rough; unset specular and shininess
		// fall back to the stage's [clay_face] values.
		s := [4]float32{0, float32(cf.Specular), float32(cf.Shininess), 0}
		if ev != nil {
			e := ev.Surface[i]
			s[0], s[3] = e[0], e[3]
			if e[1] >= 0 {
				s[1] = e[1]
			}
			if e[2] >= 0 {
				s[2] = e[2]
			}
		}
		for _, v := range s {
			f32(float64(v))
		}
	}
	for i := 0; i < clay.MaxParts; i++ {
		var g clay.GPUPart
		if i < nparts {
			g = ev.Parts[i]
		}
		for _, v := range g {
			f32(float64(v))
		}
	}
	for _, w := range cf.Frame.Weights {
		f32(float64(w))
	}
	if o != clayBytes {
		panic("packClay: layout drifted from msl/clay_decl.h")
	}

	// World box: the head box's eight corners through M.
	for i := range lo {
		lo[i], hi[i] = math.MaxFloat32, -math.MaxFloat32
	}
	for corner := 0; corner < 8; corner++ {
		p := [3]float64{float64(b[0]), float64(b[1]), float64(b[2])}
		for k := 0; k < 3; k++ {
			if corner&(1<<k) != 0 {
				p[k] = -p[k]
			}
		}
		for row := 0; row < 3; row++ {
			w := float32(m[row][0]*p[0] + m[row][1]*p[1] + m[row][2]*p[2] + m[row][3])
			lo[row] = min(lo[row], w)
			hi[row] = max(hi[row], w)
		}
	}
	return lo, hi
}

func inv3(m [3][3]float64) [3][3]float64 {
	det := m[0][0]*(m[1][1]*m[2][2]-m[1][2]*m[2][1]) -
		m[0][1]*(m[1][0]*m[2][2]-m[1][2]*m[2][0]) +
		m[0][2]*(m[1][0]*m[2][1]-m[1][1]*m[2][0])
	if det == 0 {
		return [3][3]float64{}
	}
	id := 1 / det
	return [3][3]float64{
		{(m[1][1]*m[2][2] - m[1][2]*m[2][1]) * id, (m[0][2]*m[2][1] - m[0][1]*m[2][2]) * id, (m[0][1]*m[1][2] - m[0][2]*m[1][1]) * id},
		{(m[1][2]*m[2][0] - m[1][0]*m[2][2]) * id, (m[0][0]*m[2][2] - m[0][2]*m[2][0]) * id, (m[0][2]*m[1][0] - m[0][0]*m[1][2]) * id},
		{(m[1][0]*m[2][1] - m[1][1]*m[2][0]) * id, (m[0][1]*m[2][0] - m[0][0]*m[2][1]) * id, (m[0][0]*m[1][1] - m[0][1]*m[1][0]) * id},
	}
}
