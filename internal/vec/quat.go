package vec

import "math"

// Quat is a rotation quaternion (x, y, z, w).
type Quat struct{ X, Y, Z, W float64 }

// QuatIdentity is the zero rotation.
var QuatIdentity = Quat{W: 1}

// QuatAxisAngle rotates by rad radians about axis (need not be unit length).
func QuatAxisAngle(axis V, rad float64) Quat {
	a := axis.Normalize()
	s, c := math.Sincos(rad / 2)
	return Quat{a.X * s, a.Y * s, a.Z * s, c}
}

// Mul returns q*r: apply r first, then q.
func (q Quat) Mul(r Quat) Quat {
	return Quat{
		q.W*r.X + q.X*r.W + q.Y*r.Z - q.Z*r.Y,
		q.W*r.Y - q.X*r.Z + q.Y*r.W + q.Z*r.X,
		q.W*r.Z + q.X*r.Y - q.Y*r.X + q.Z*r.W,
		q.W*r.W - q.X*r.X - q.Y*r.Y - q.Z*r.Z,
	}
}

// Conj is the inverse of a unit quaternion.
func (q Quat) Conj() Quat { return Quat{-q.X, -q.Y, -q.Z, q.W} }

// Dot is the 4D dot product.
func (q Quat) Dot(r Quat) float64 { return q.X*r.X + q.Y*r.Y + q.Z*r.Z + q.W*r.W }

// Normalize returns q at unit length (identity for a zero quaternion).
func (q Quat) Normalize() Quat {
	l := math.Sqrt(q.Dot(q))
	if l == 0 {
		return QuatIdentity
	}
	return Quat{q.X / l, q.Y / l, q.Z / l, q.W / l}
}

// Rotate applies q to v.
func (q Quat) Rotate(v V) V {
	u := V{q.X, q.Y, q.Z}
	t := u.Cross(v).Scale(2)
	return v.Add(t.Scale(q.W)).Add(u.Cross(t))
}

// Slerp interpolates from q to r along the shortest arc.
func (q Quat) Slerp(r Quat, t float64) Quat {
	d := q.Dot(r)
	if d < 0 {
		r = Quat{-r.X, -r.Y, -r.Z, -r.W}
		d = -d
	}
	if d > 0.9995 {
		return Quat{
			q.X + (r.X-q.X)*t, q.Y + (r.Y-q.Y)*t,
			q.Z + (r.Z-q.Z)*t, q.W + (r.W-q.W)*t,
		}.Normalize()
	}
	th := math.Acos(d)
	s := math.Sin(th)
	a, b := math.Sin((1-t)*th)/s, math.Sin(t*th)/s
	return Quat{a*q.X + b*r.X, a*q.Y + b*r.Y, a*q.Z + b*r.Z, a*q.W + b*r.W}
}

// Angle returns the rotation angle (radians, 0..π) between q and r.
func (q Quat) Angle(r Quat) float64 {
	return 2 * math.Acos(math.Min(1, math.Abs(q.Dot(r))))
}

// Rows returns the row-major 3x3 rotation matrix.
func (q Quat) Rows() [9]float64 {
	x, y, z, w := q.X, q.Y, q.Z, q.W
	return [9]float64{
		1 - 2*(y*y+z*z), 2 * (x*y - z*w), 2 * (x*z + y*w),
		2 * (x*y + z*w), 1 - 2*(x*x+z*z), 2 * (y*z - x*w),
		2 * (x*z - y*w), 2 * (y*z + x*w), 1 - 2*(x*x+y*y),
	}
}

// Pose is a rigid transform: rotate by Rot, then translate by Pos.
type Pose struct {
	Pos V
	Rot Quat
}

// PoseIdentity is the identity transform.
var PoseIdentity = Pose{Rot: QuatIdentity}

// Mul returns p*o: o expressed in p's frame (apply o, then p).
func (p Pose) Mul(o Pose) Pose {
	return Pose{Pos: p.Pos.Add(p.Rot.Rotate(o.Pos)), Rot: p.Rot.Mul(o.Rot).Normalize()}
}

// Inverse returns the inverse transform.
func (p Pose) Inverse() Pose {
	inv := p.Rot.Conj()
	return Pose{Pos: inv.Rotate(p.Pos.Neg()), Rot: inv}
}

// Apply transforms a point.
func (p Pose) Apply(v V) V { return p.Pos.Add(p.Rot.Rotate(v)) }
