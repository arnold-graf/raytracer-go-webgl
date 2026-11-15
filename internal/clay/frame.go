package clay

import (
	"math"
	"strings"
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

// HeadFromCamera turns a tracked head rotation, in the webcam's frame (x
// right in the unmirrored image, y up, the face looking along +Z at rest),
// into Frame.Head, whose head space faces -Z. It conjugates the rotation by
// a half turn about Y and drops the translation: the performer turning to
// their left turns the head to its own left. Head translation is the clay
// layer's business (M4).
func HeadFromCamera(m [16]float32) [16]float32 {
	// diag(-1, 1, -1) * R * diag(-1, 1, -1).
	d := [3]float32{-1, 1, -1}
	out := Identity
	for c := 0; c < 3; c++ {
		for r := 0; r < 3; r++ {
			out[c*4+r] = d[r] * d[c] * m[c*4+r]
		}
	}
	return out
}

// mirrorPair maps every "...Left" channel to its "...Right" twin and back;
// other channels map to themselves.
var mirrorPair = func() [NumChannels]Channel {
	var m [NumChannels]Channel
	for c := Channel(0); c < NumChannels; c++ {
		m[c] = c
		name := c.String()
		var twin string
		switch {
		case strings.HasSuffix(name, "Left"):
			twin = strings.TrimSuffix(name, "Left") + "Right"
		case strings.HasSuffix(name, "Right"):
			twin = strings.TrimSuffix(name, "Right") + "Left"
		default:
			continue
		}
		if t, ok := ChannelByName(twin); ok {
			m[c] = t
		}
	}
	return m
}()

// Mirror returns f as seen in a mirror: every Left channel trades places
// with its Right twin, and the head pose is reflected across head space's
// x = 0 plane (yaw and roll change sign, pitch stays). The performer winks
// their left eye and the head on screen closes the eye on the same side of
// the screen.
func Mirror(f Frame) Frame {
	out := f
	for c := range f.Weights {
		out.Weights[mirrorPair[c]] = f.Weights[c]
	}
	// diag(-1, 1, 1) * M * diag(-1, 1, 1), translation included.
	for c := 0; c < 4; c++ {
		for r := 0; r < 3; r++ {
			s := float32(1)
			if (r == 0) != (c == 0) {
				s = -1
			}
			out.Head[c*4+r] = s * f.Head[c*4+r]
		}
	}
	return out
}
