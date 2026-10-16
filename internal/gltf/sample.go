package gltf

import (
	"sort"

	"raytracer/internal/vec"
)

// Local is a node's local transform (scale kept separately from the rigid part).
type Local struct {
	T vec.V
	R vec.Quat
	S vec.V
}

// RestLocals returns every node's rest local transform.
func (d *Document) RestLocals() []Local {
	out := make([]Local, len(d.Nodes))
	for i, n := range d.Nodes {
		out[i] = Local{
			T: vec.New(n.Translation[0], n.Translation[1], n.Translation[2]),
			R: vec.Quat{X: n.Rotation[0], Y: n.Rotation[1], Z: n.Rotation[2], W: n.Rotation[3]}.Normalize(),
			S: vec.New(n.Scale[0], n.Scale[1], n.Scale[2]),
		}
	}
	return out
}

// SampleLocals returns every node's local transform at time t of anim
// (clamped to the clip); nodes the clip doesn't drive keep their rest pose.
func (d *Document) SampleLocals(anim *Animation, t float64) []Local {
	out := d.RestLocals()
	if anim == nil {
		return out
	}
	var buf [4]float64
	for i := range anim.Channels {
		ch := &anim.Channels[i]
		if ch.Node < 0 || ch.Node >= len(out) {
			continue
		}
		v := ch.sample(t, buf[:])
		switch ch.Path {
		case PathTranslation:
			out[ch.Node].T = vec.New(v[0], v[1], v[2])
		case PathRotation:
			out[ch.Node].R = vec.Quat{X: v[0], Y: v[1], Z: v[2], W: v[3]}.Normalize()
		case PathScale:
			out[ch.Node].S = vec.New(v[0], v[1], v[2])
		}
	}
	return out
}

// ModelPoses composes locals down the hierarchy into rigid model-space poses.
// Scale is applied to child translations but dropped from the rotations, which
// is exact for the uniform or unit scales of character rigs.
func (d *Document) ModelPoses(locals []Local) []vec.Pose {
	out := make([]vec.Pose, len(d.Nodes))
	scale := make([]vec.V, len(d.Nodes))
	done := make([]bool, len(d.Nodes))
	var visit func(i int)
	visit = func(i int) {
		if done[i] {
			return
		}
		l := locals[i]
		p := d.Nodes[i].Parent
		if p < 0 {
			out[i] = vec.Pose{Pos: l.T, Rot: l.R}
			scale[i] = l.S
		} else {
			visit(p)
			t := l.T.Mul(scale[p])
			out[i] = out[p].Mul(vec.Pose{Pos: t, Rot: l.R})
			scale[i] = scale[p].Mul(l.S)
		}
		done[i] = true
	}
	for i := range d.Nodes {
		visit(i)
	}
	return out
}

// sample interpolates the channel at t into buf (3 or 4 values).
func (c *Channel) sample(t float64, buf []float64) []float64 {
	comps := 3
	if c.Path == PathRotation {
		comps = 4
	}
	v := buf[:comps]
	n := len(c.Times)
	if n == 0 {
		return v
	}
	if t <= c.Times[0] || n == 1 {
		copy(v, c.Values[:comps])
		return v
	}
	if t >= c.Times[n-1] {
		copy(v, c.Values[(n-1)*comps:n*comps])
		return v
	}
	k := sort.SearchFloat64s(c.Times, t) // first key >= t, k >= 1
	a, b := c.Values[(k-1)*comps:k*comps], c.Values[k*comps:(k+1)*comps]
	if c.Step {
		copy(v, a)
		return v
	}
	f := (t - c.Times[k-1]) / (c.Times[k] - c.Times[k-1])
	if comps == 4 {
		q := vec.Quat{X: a[0], Y: a[1], Z: a[2], W: a[3]}.Slerp(vec.Quat{X: b[0], Y: b[1], Z: b[2], W: b[3]}, f)
		v[0], v[1], v[2], v[3] = q.X, q.Y, q.Z, q.W
		return v
	}
	for i := range v {
		v[i] = a[i] + (b[i]-a[i])*f
	}
	return v
}
