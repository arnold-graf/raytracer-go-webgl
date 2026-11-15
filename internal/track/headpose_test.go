package track

import (
	"math"
	"math/rand"
	"testing"

	"raytracer/internal/clay"
)

func rotYPR(yaw, pitch, roll float64) [3][3]float64 {
	m := clay.HeadRotation(yaw, pitch, roll, [3]float64{})
	var r [3][3]float64
	for c := 0; c < 3; c++ {
		for row := 0; row < 3; row++ {
			r[row][c] = float64(m[c*4+row])
		}
	}
	return r
}

func angleBetween(a, b [3][3]float64) float64 {
	var tr float64
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			tr += a[i][j] * b[i][j]
		}
	}
	return math.Acos(math.Max(-1, math.Min(1, (tr-1)/2))) * 180 / math.Pi
}

func apply(p Pose, v [3]float64) [3]float64 {
	var out [3]float64
	for r := 0; r < 3; r++ {
		out[r] = p.Scale*(p.R[r][0]*v[0]+p.R[r][1]*v[1]+p.R[r][2]*v[2]) + p.T[r]
	}
	return out
}

// syntheticGeometry is a head-sized random point cloud with a weighted basis
// over a third of it.
func syntheticGeometry(rng *rand.Rand) *FaceGeometry {
	g := &FaceGeometry{}
	for i := range g.Canonical {
		g.Canonical[i] = [3]float64{rng.Float64()*14 - 7, rng.Float64()*18 - 9, rng.Float64()*8 - 2}
	}
	for i := 0; i < NumMeshLandmarks; i += 3 {
		g.Basis = append(g.Basis, WeightedLandmark{ID: i, Weight: 0.01 + rng.Float64()*0.1})
	}
	return g
}

func TestUmeyamaRecoversSimilarity(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	g := syntheticGeometry(rng)
	want := Pose{R: rotYPR(0.4, -0.2, 0.1), T: [3]float64{3, -4, -40}, Scale: 1.07}
	dst := make([][3]float64, NumMeshLandmarks)
	for i, v := range g.Canonical {
		dst[i] = apply(want, v)
	}
	got, err := weightedUmeyama(g.Canonical[:], dst, g.Basis)
	if err != nil {
		t.Fatal(err)
	}
	if a := angleBetween(got.R, want.R); a > 0.1 {
		t.Errorf("rotation off by %.4f°, want < 0.1°", a)
	}
	if d := math.Abs(got.Scale/want.Scale - 1); d > 0.001 {
		t.Errorf("scale %.5f, want %.5f (within 0.1%%)", got.Scale, want.Scale)
	}
	for k := range got.T {
		if math.Abs(got.T[k]-want.T[k]) > 1e-6 {
			t.Errorf("translation %v, want %v", got.T, want.T)
			break
		}
	}
}

// TestPoseSolverOnProjectedFace renders the canonical points through a
// pinhole camera matching the solver's frustum, produces landmarks the way
// the face mesh does (pixels, z relative and scaled like x), and checks the
// pose comes back.
func TestPoseSolverOnProjectedFace(t *testing.T) {
	rng := rand.New(rand.NewSource(2))
	g := syntheticGeometry(rng)
	s := &PoseSolver{g: g, FovYDeg: DefaultFovYDeg}
	const w, h = 1280, 720
	f := float64(h) / 2 / math.Tan(DefaultFovYDeg/2*math.Pi/180) // focal length in pixels
	for _, c := range []struct{ yaw, pitch, roll float64 }{{0, 0, 0}, {0.35, 0, 0}, {-0.3, 0.2, 0.1}, {0.1, -0.35, -0.15}} {
		want := Pose{R: rotYPR(c.yaw, c.pitch, c.roll), T: [3]float64{4, -2, -45}, Scale: 1}
		var lm Landmarks
		var cam [NumMeshLandmarks][3]float64
		var zMean float64
		for i, v := range g.Canonical {
			cam[i] = apply(want, v)
			zMean += cam[i][2]
		}
		zMean /= NumMeshLandmarks
		for i, p := range cam {
			x := w/2 + f*p[0]/-p[2]
			y := h/2 - f*p[1]/-p[2]
			// Relative depth, positive away from the camera, in pixels at the
			// face's mean depth.
			z := (zMean - p[2]) * f / -zMean
			lm[i] = [3]float32{float32(x), float32(y), float32(z)}
		}
		got, err := s.Solve(&lm, w, h)
		if err != nil {
			t.Fatal(err)
		}
		if a := angleBetween(got.R, want.R); a > 1 {
			t.Errorf("%+v: rotation off by %.2f°, want < 1°", c, a)
		}
		if d := math.Abs(got.T[2] - want.T[2]); d > 0.05*-want.T[2] {
			t.Errorf("%+v: depth %.1f cm, want %.1f within 5%%", c, got.T[2], want.T[2])
		}
	}
}

func TestYawPitchRollInvertsHeadRotation(t *testing.T) {
	for _, c := range [][3]float64{{0.3, -0.2, 0.1}, {-1.2, 0.5, -0.4}, {0, 0, 0}} {
		y, p, r := Pose{R: rotYPR(c[0], c[1], c[2])}.YawPitchRoll()
		if math.Abs(y-c[0]) > 1e-6 || math.Abs(p-c[1]) > 1e-6 || math.Abs(r-c[2]) > 1e-6 {
			t.Errorf("YawPitchRoll(%v) = %.4f %.4f %.4f", c, y, p, r)
		}
	}
}

func TestPoseMatrixRoundTrip(t *testing.T) {
	p := Pose{R: rotYPR(0.3, 0.1, -0.2), T: [3]float64{1, 2, -30}, Scale: 1.1}
	q := PoseFromMatrix(p.Matrix())
	if a := angleBetween(p.R, q.R); a > 1e-3 || math.Abs(q.Scale-1.1) > 1e-5 || math.Abs(q.T[2]+30) > 1e-4 {
		t.Fatalf("round trip %+v -> %+v", p, q)
	}
}

func TestQuaternionRoundTrip(t *testing.T) {
	for _, c := range [][3]float64{{0.3, -0.2, 0.1}, {3.0, 0.1, 0.2}, {0.1, 1.4, 0}, {0, 0, 3.1}} {
		// Entry-wise: an angle from acos near 1 cannot resolve float32-built
		// matrices finely enough.
		r := rotYPR(c[0], c[1], c[2])
		q := matFromQuat(quatFromMat(r))
		for i := range r {
			for j := range r[i] {
				if d := math.Abs(r[i][j] - q[i][j]); d > 1e-6 {
					t.Errorf("%v: entry (%d,%d) off by %.2g after the round trip", c, i, j, d)
				}
			}
		}
	}
}

func TestOneEuroStepResponse(t *testing.T) {
	f := NewOneEuro(EuroMinCutoff, EuroBeta)
	const dt = 1.0 / 30
	if v := f.Filter(0, 0); v != 0 {
		t.Fatalf("first sample %v, want it passed through", v)
	}
	var prev float64
	var settled float64 = -1
	for i := 1; i <= 90; i++ {
		v := f.Filter(1, float64(i)*dt)
		if v < prev || v > 1 {
			t.Fatalf("step %d: %v after %v, want monotonic within [0, 1]", i, v, prev)
		}
		if settled < 0 && v > 0.95 {
			settled = float64(i) * dt
		}
		prev = v
	}
	// A steady input is followed fully; a 1 Hz minimum cutoff with a little
	// speed adaptation gets within 5% in well under a second.
	if settled < 0 || settled > 0.6 {
		t.Fatalf("reached 95%% after %.2f s, want under 0.6 s", settled)
	}
	if prev < 0.999 {
		t.Fatalf("after 3 s at 1: %v", prev)
	}
	// Faster movement must lag less: beta raises the cutoff with speed.
	slow, fast := NewOneEuro(EuroMinCutoff, 0), NewOneEuro(EuroMinCutoff, 1)
	slow.Filter(0, 0)
	fast.Filter(0, 0)
	if a, b := slow.Filter(10, dt), fast.Filter(10, dt); b <= a {
		t.Fatalf("beta 1 gave %v, beta 0 %v: speed did not raise the cutoff", b, a)
	}
}
