package track

import "math"

// OneEuro is the One Euro filter (Casiez et al. 2012): a low-pass whose
// cutoff rises with the signal's speed, so slow movement is smoothed and
// fast movement is not lagged.
type OneEuro struct {
	MinCutoff, Beta, DCutoff float64

	have  bool
	x, dx float64
	t     float64
}

// NewOneEuro makes a filter with the derivative cutoff at 1 Hz.
func NewOneEuro(minCutoff, beta float64) OneEuro {
	return OneEuro{MinCutoff: minCutoff, Beta: beta, DCutoff: 1}
}

func euroAlpha(cutoff, dt float64) float64 {
	tau := 1 / (2 * math.Pi * cutoff)
	return 1 / (1 + tau/dt)
}

// Filter adds sample x at time t (seconds) and returns the filtered value.
func (f *OneEuro) Filter(x, t float64) float64 {
	if !f.have || t <= f.t {
		if !f.have {
			f.x, f.dx = x, 0
		}
		f.have, f.t = true, math.Max(t, f.t)
		return f.x
	}
	dt := t - f.t
	f.t = t
	dx := (x - f.x) / dt
	f.dx += euroAlpha(f.DCutoff, dt) * (dx - f.dx)
	cutoff := f.MinCutoff + f.Beta*math.Abs(f.dx)
	f.x += euroAlpha(cutoff, dt) * (x - f.x)
	return f.x
}

// Reset forgets the history; the next sample passes through.
func (f *OneEuro) Reset() { f.have = false }

// Smoother applies One Euro filters to every weight channel and to the head
// pose: translation per axis, rotation as a quaternion kept in one
// hemisphere and renormalized.
type Smoother struct {
	w    [len(Weights{})]OneEuro
	t    [3]OneEuro
	q    [4]OneEuro
	qp   [4]float64
	have bool
}

// Default One Euro settings from the plan: light, because the clay layer
// does the heavy stylisation.
const (
	EuroMinCutoff = 1.0
	EuroBeta      = 0.02
)

// NewSmoother uses the same settings for every channel.
func NewSmoother(minCutoff, beta float64) *Smoother {
	s := &Smoother{}
	for i := range s.w {
		s.w[i] = NewOneEuro(minCutoff, beta)
	}
	for i := range s.t {
		s.t[i] = NewOneEuro(minCutoff, beta)
	}
	for i := range s.q {
		s.q[i] = NewOneEuro(minCutoff, beta)
	}
	return s
}

// Reset forgets the history (after the face was lost).
func (s *Smoother) Reset() {
	for i := range s.w {
		s.w[i].Reset()
	}
	for i := range s.t {
		s.t[i].Reset()
	}
	for i := range s.q {
		s.q[i].Reset()
	}
	s.have = false
}

// Filter smooths w and p in place at time t (seconds).
func (s *Smoother) Filter(w *Weights, p *Pose, t float64) {
	for i := range w {
		w[i] = float32(s.w[i].Filter(float64(w[i]), t))
	}
	for i := range p.T {
		p.T[i] = s.t[i].Filter(p.T[i], t)
	}
	q := quatFromMat(p.R)
	if s.have && q[0]*s.qp[0]+q[1]*s.qp[1]+q[2]*s.qp[2]+q[3]*s.qp[3] < 0 {
		for i := range q {
			q[i] = -q[i]
		}
	}
	s.qp, s.have = q, true
	var n float64
	for i := range q {
		q[i] = s.q[i].Filter(q[i], t)
		n += q[i] * q[i]
	}
	n = math.Sqrt(n)
	for i := range q {
		q[i] /= n
	}
	p.R = matFromQuat(q)
}

// quatFromMat returns (w, x, y, z) for a rotation matrix.
func quatFromMat(r [3][3]float64) [4]float64 {
	tr := r[0][0] + r[1][1] + r[2][2]
	var q [4]float64
	switch {
	case tr > 0:
		s := math.Sqrt(tr+1) * 2
		q = [4]float64{s / 4, (r[2][1] - r[1][2]) / s, (r[0][2] - r[2][0]) / s, (r[1][0] - r[0][1]) / s}
	case r[0][0] > r[1][1] && r[0][0] > r[2][2]:
		s := math.Sqrt(1+r[0][0]-r[1][1]-r[2][2]) * 2
		q = [4]float64{(r[2][1] - r[1][2]) / s, s / 4, (r[0][1] + r[1][0]) / s, (r[0][2] + r[2][0]) / s}
	case r[1][1] > r[2][2]:
		s := math.Sqrt(1+r[1][1]-r[0][0]-r[2][2]) * 2
		q = [4]float64{(r[0][2] - r[2][0]) / s, (r[0][1] + r[1][0]) / s, s / 4, (r[1][2] + r[2][1]) / s}
	default:
		s := math.Sqrt(1+r[2][2]-r[0][0]-r[1][1]) * 2
		q = [4]float64{(r[1][0] - r[0][1]) / s, (r[0][2] + r[2][0]) / s, (r[1][2] + r[2][1]) / s, s / 4}
	}
	return q
}

func matFromQuat(q [4]float64) [3][3]float64 {
	w, x, y, z := q[0], q[1], q[2], q[3]
	return [3][3]float64{
		{1 - 2*(y*y+z*z), 2 * (x*y - w*z), 2 * (x*z + w*y)},
		{2 * (x*y + w*z), 1 - 2*(x*x+z*z), 2 * (y*z - w*x)},
		{2 * (x*z - w*y), 2 * (y*z + w*x), 1 - 2*(x*x+y*y)},
	}
}
