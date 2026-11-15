package clay

import (
	"math"
)

// Frame is one held claymation pose: the plan's ClayFrame. Its layout is the
// GPU's (16-byte aligned members, 288 bytes; asserted in frame_test.go), so it
// can be copied into a uniform as is. The timestamp stays on the CPU side, in
// HeldFrame.
type Frame struct {
	HeldFrameIndex uint32
	MouthKeypose   uint32
	BoilSeed       uint32
	Exposure       float32
	// Weights are the final channel weights, post-quantise and post-jitter,
	// indexed by Channel.
	Weights [NumChannels]float32
	// Head is a column-major 4x4: head space to performer space. Both are in
	// head units, and identity is the neutral pose. It must stay rigid
	// (rotation and translation only): the renderer's march relies on it
	// preserving lengths.
	Head [16]float32
}

// HeldFrame is what the clay layer publishes and clay.bin records.
type HeldFrame struct {
	TimeNs int64
	Frame  Frame
}

// Identity is the 4x4 identity in Frame.Head's layout.
var Identity = [16]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}

// NeutralFrame returns the rest pose: all weights 0, identity head, exposure 1.
func NeutralFrame() Frame {
	return Frame{Exposure: 1, Head: Identity}
}

// HeadBounds is the half extent, in head units, of the head-space box the face
// fits in, centred on the head origin. The renderer marches only inside it.
// M0's placeholder (msl/clay.h clay_sdf) reaches about 0.65 forward and 0.9
// down with the jaw fully open; the margin covers the smooth-min blend.
var HeadBounds = [3]float32{0.7, 1.0, 0.7}

// HeadRotation returns a column-major rigid transform: yaw about +Y, then
// pitch about +X, then roll about +Z (radians), followed by the translation t
// in head units.
func HeadRotation(yaw, pitch, roll float64, t [3]float64) [16]float32 {
	cy, sy := math.Cos(yaw), math.Sin(yaw)
	cp, sp := math.Cos(pitch), math.Sin(pitch)
	cr, sr := math.Cos(roll), math.Sin(roll)
	// R = Ry * Rx * Rz, row-major here.
	r := [3][3]float64{
		{cy*cr + sy*sp*sr, -cy*sr + sy*sp*cr, sy * cp},
		{cp * sr, cp * cr, -sp},
		{-sy*cr + cy*sp*sr, sy*sr + cy*sp*cr, cy * cp},
	}
	var m [16]float32
	for c := 0; c < 3; c++ {
		for row := 0; row < 3; row++ {
			m[c*4+row] = float32(r[row][c])
		}
	}
	m[12], m[13], m[14], m[15] = float32(t[0]), float32(t[1]), float32(t[2]), 1
	return m
}
