package clay

import (
	"math"
	"strings"
	"testing"
	"unsafe"
)

// The GPU layout of ClayFrame: 288 bytes, Weights at 16, Head at 224.
func TestFrameLayout(t *testing.T) {
	var f Frame
	if got := unsafe.Sizeof(f); got != 288 {
		t.Fatalf("sizeof(Frame) = %d, want 288", got)
	}
	if got := unsafe.Offsetof(f.Weights); got != 16 {
		t.Fatalf("Weights at %d, want 16", got)
	}
	if got := unsafe.Offsetof(f.Head); got != 224 {
		t.Fatalf("Head at %d, want 224", got)
	}
}

func TestChannelNames(t *testing.T) {
	if NumChannels != 52 {
		t.Fatalf("NumChannels = %d, want 52", NumChannels)
	}
	seen := map[string]bool{}
	for c := Channel(0); c < NumChannels; c++ {
		n := c.String()
		if n == "" || seen[n] {
			t.Fatalf("channel %d has empty or duplicate name %q", c, n)
		}
		seen[n] = true
		if back, ok := ChannelByName(n); !ok || back != c {
			t.Fatalf("ChannelByName(%q) = %d, %v", n, back, ok)
		}
	}
	if JawOpen.String() != "jawOpen" || CheekPuff.String() != "cheekPuff" {
		t.Fatalf("jawOpen/cheekPuff names wrong: %s %s", JawOpen, CheekPuff)
	}
}

// msl/clay_decl.h reads these two channels by index.
func TestShaderChannelIndices(t *testing.T) {
	if CheekPuff != 6 || JawOpen != 25 {
		t.Fatalf("CheekPuff = %d, JawOpen = %d; msl/clay_decl.h expects 6 and 25", CheekPuff, JawOpen)
	}
}

// HeadRotation is rigid: columns orthonormal, determinant +1.
func TestHeadRotationRigid(t *testing.T) {
	m := HeadRotation(0.3, -0.2, 0.1, [3]float64{0.1, 0.2, 0.3})
	col := func(c int) [3]float64 {
		return [3]float64{float64(m[c*4]), float64(m[c*4+1]), float64(m[c*4+2])}
	}
	dot := func(a, b [3]float64) float64 { return a[0]*b[0] + a[1]*b[1] + a[2]*b[2] }
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			want := 0.0
			if i == j {
				want = 1
			}
			if d := dot(col(i), col(j)); math.Abs(d-want) > 1e-6 {
				t.Fatalf("col %d . col %d = %v, want %v", i, j, d, want)
			}
		}
	}
	a, b, c := col(0), col(1), col(2)
	cross := [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
	if d := dot(cross, c); math.Abs(d-1) > 1e-6 {
		t.Fatalf("det = %v, want 1", d)
	}
	if m[12] != 0.1 || m[13] != 0.2 || m[14] != 0.3 || m[15] != 1 {
		t.Fatalf("translation column = %v", m[12:])
	}
}

// Dummy holds each pose for a whole held frame.
func TestDummyHolds(t *testing.T) {
	a := Dummy(1.0 / DummyHoldFPS * 3.1)
	b := Dummy(1.0 / DummyHoldFPS * 3.9)
	if a != b {
		t.Fatal("two times inside one held frame gave different poses")
	}
	c := Dummy(1.0 / DummyHoldFPS * 4.1)
	if c.HeldFrameIndex != a.HeldFrameIndex+1 {
		t.Fatalf("held index %d -> %d, want +1", a.HeldFrameIndex, c.HeldFrameIndex)
	}
}

func TestHeadFromCameraTurnsTheSameWay(t *testing.T) {
	// The performer turns to their left: in the camera frame, their face's
	// forward (+Z) swings towards +X. The clay head, facing -Z in head space
	// and turned towards the camera on stage, must turn to its own left too:
	// its forward (-Z) swings towards -X in head space.
	m := HeadFromCamera(HeadRotation(0.3, 0, 0, [3]float64{5, 6, 7}))
	fx, fz := -m[8], -m[10] // head-space image of -Z: minus the third column
	if fx >= 0 || fz >= 0 {
		t.Fatalf("forward went to (%v, %v), want -X and still -Z", fx, fz)
	}
	if m[12] != 0 || m[13] != 0 || m[14] != 0 || m[15] != 1 {
		t.Fatalf("translation %v, want dropped", m[12:])
	}
}

func TestMirror(t *testing.T) {
	f := NeutralFrame()
	f.Weights[EyeBlinkLeft] = 1
	f.Weights[MouthLeft] = 0.5
	f.Weights[JawOpen] = 0.3
	f.Head = HeadRotation(0.3, 0.2, 0.1, [3]float64{0.1, 0, 0})
	m := Mirror(f)
	if m.Weights[EyeBlinkRight] != 1 || m.Weights[EyeBlinkLeft] != 0 || m.Weights[MouthRight] != 0.5 || m.Weights[JawOpen] != 0.3 {
		t.Fatalf("weights not swapped: blinkL %v blinkR %v mouthR %v jaw %v",
			m.Weights[EyeBlinkLeft], m.Weights[EyeBlinkRight], m.Weights[MouthRight], m.Weights[JawOpen])
	}
	want := HeadRotation(-0.3, 0.2, -0.1, [3]float64{-0.1, 0, 0})
	for i := range want {
		if d := m.Head[i] - want[i]; d > 1e-6 || d < -1e-6 {
			t.Fatalf("head %v, want yaw and roll negated: %v", m.Head, want)
		}
	}
	if Mirror(m) != f {
		t.Fatal("mirroring twice is not the identity")
	}
	for c := Channel(0); c < NumChannels; c++ {
		if n := c.String(); (strings.HasSuffix(n, "Left") || strings.HasSuffix(n, "Right")) && mirrorPair[c] == c {
			t.Errorf("%s has no twin", n)
		}
	}
}
