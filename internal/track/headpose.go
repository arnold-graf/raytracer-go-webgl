package track

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"

	"gonum.org/v1/gonum/mat"
)

// NumMeshLandmarks is the face mesh without the iris points: the canonical
// face model's vertex count.
const NumMeshLandmarks = 468

// FaceGeometry is MediaPipe's canonical face (cm; x towards the subject's
// left, y up, z out of the face) and the weighted landmarks its Procrustes
// solver fits, decoded into assets/models/face/face_geometry.json by
// tools/clayface/face_geometry.py.
type FaceGeometry struct {
	Canonical [NumMeshLandmarks][3]float64
	Basis     []WeightedLandmark
}

// WeightedLandmark is one landmark of the Procrustes basis.
type WeightedLandmark struct {
	ID     int
	Weight float64
}

// LoadFaceGeometry reads face_geometry.json from the model directory.
func LoadFaceGeometry() (*FaceGeometry, error) {
	path, err := ModelPath("face_geometry.json")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Canonical [][3]float64 `json:"canonical"`
		Basis     [][2]float64 `json:"procrustes_basis"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(raw.Canonical) != NumMeshLandmarks || len(raw.Basis) == 0 {
		return nil, fmt.Errorf("%s: %d vertices, %d basis landmarks", path, len(raw.Canonical), len(raw.Basis))
	}
	g := &FaceGeometry{}
	copy(g.Canonical[:], raw.Canonical)
	for _, b := range raw.Basis {
		g.Basis = append(g.Basis, WeightedLandmark{ID: int(b[0]), Weight: b[1]})
	}
	return g, nil
}

// Pose is a rigid head pose in metric camera space: centimetres, camera at
// the origin looking down -z, y up, x right in the (unmirrored) image. It
// maps the canonical face into that space: p_camera = Scale * R p + T.
type Pose struct {
	R     [3][3]float64
	T     [3]float64
	Scale float64
}

// Matrix returns the pose as a column-major 4x4 (MediaPipe's facial
// transformation matrix).
func (p Pose) Matrix() [16]float32 {
	var m [16]float32
	for c := 0; c < 3; c++ {
		for r := 0; r < 3; r++ {
			m[c*4+r] = float32(p.Scale * p.R[r][c])
		}
		m[12+c] = float32(p.T[c])
	}
	m[15] = 1
	return m
}

// PoseFromMatrix is Matrix's inverse.
func PoseFromMatrix(m [16]float32) Pose {
	var p Pose
	p.Scale = math.Sqrt(float64(m[0]*m[0] + m[1]*m[1] + m[2]*m[2]))
	if p.Scale == 0 {
		p.Scale = 1
	}
	for c := 0; c < 3; c++ {
		for r := 0; r < 3; r++ {
			p.R[r][c] = float64(m[c*4+r]) / p.Scale
		}
		p.T[c] = float64(m[12+c])
	}
	return p
}

// YawPitchRoll decomposes R as Ry(yaw) * Rx(pitch) * Rz(roll), the order
// clay.HeadRotation composes. With the face towards the camera, positive yaw
// turns it to the subject's left (image right), positive pitch tips it down,
// and positive roll tilts the top of the head to the subject's right.
func (p Pose) YawPitchRoll() (yaw, pitch, roll float64) {
	r := p.R
	pitch = math.Asin(math.Max(-1, math.Min(1, -r[1][2])))
	yaw = math.Atan2(r[0][2], r[2][2])
	roll = math.Atan2(r[1][0], r[1][1])
	return
}

// PoseSolver fits the canonical face to tracked landmarks the way MediaPipe's
// face geometry pipeline does: the landmarks are placed in a perspective
// frustum, their depth is recovered from two passes of scale estimation, and
// a weighted Procrustes (Umeyama) fit over the basis landmarks gives the
// pose. Depth, and so the translation's z, rests on the assumed field of
// view and an average face size; treat it as approximate.
type PoseSolver struct {
	g *FaceGeometry
	// FovYDeg is the camera's assumed vertical field of view. MediaPipe's
	// default is 63 degrees.
	FovYDeg float64

	pts [NumMeshLandmarks][3]float64
	tmp [NumMeshLandmarks][3]float64
}

// DefaultFovYDeg matches MediaPipe's face geometry environment.
const DefaultFovYDeg = 63

const nearPlane = 1.0

// NewPoseSolver loads the face geometry.
func NewPoseSolver() (*PoseSolver, error) {
	g, err := LoadFaceGeometry()
	if err != nil {
		return nil, err
	}
	return &PoseSolver{g: g, FovYDeg: DefaultFovYDeg}, nil
}

// Solve fits the pose to lm, tracked in a w x h image.
func (s *PoseSolver) Solve(lm *Landmarks, w, h int) (Pose, error) {
	hNear := 2 * nearPlane * math.Tan(0.5*s.FovYDeg*math.Pi/180)
	wNear := float64(w) * hNear / float64(h)
	left, bottom := -wNear/2, -hNear/2
	// ProjectXY: normalized landmarks (z scaled like x) onto the near plane,
	// origin at the bottom left.
	var depthOffset float64
	for i := range s.pts {
		x, y, z := float64(lm[i][0])/float64(w), float64(lm[i][1])/float64(h), float64(lm[i][2])/float64(w)
		s.pts[i] = [3]float64{x*wNear + left, (1-y)*hNear + bottom, z * wNear}
		depthOffset += s.pts[i][2]
	}
	depthOffset /= NumMeshLandmarks

	// First pass: scale from the projected points as they are.
	s.tmp = s.pts
	flipZ(&s.tmp)
	p1, err := s.fit(&s.tmp)
	if err != nil {
		return Pose{}, err
	}
	// Second pass: unproject at that scale and fit again.
	s.tmp = s.pts
	unproject(&s.tmp, depthOffset, p1.Scale)
	p2, err := s.fit(&s.tmp)
	if err != nil {
		return Pose{}, err
	}
	s.tmp = s.pts
	unproject(&s.tmp, depthOffset, p1.Scale*p2.Scale)
	return s.fit(&s.tmp)
}

func flipZ(p *[NumMeshLandmarks][3]float64) {
	for i := range p {
		p[i][2] = -p[i][2]
	}
}

// unproject is MoveAndRescaleZ, UnprojectXY and ChangeHandedness.
func unproject(p *[NumMeshLandmarks][3]float64, depthOffset, scale float64) {
	for i := range p {
		z := (p[i][2] - depthOffset + nearPlane) / scale
		p[i] = [3]float64{p[i][0] * z / nearPlane, p[i][1] * z / nearPlane, -z}
	}
}

func (s *PoseSolver) fit(target *[NumMeshLandmarks][3]float64) (Pose, error) {
	return weightedUmeyama(s.g.Canonical[:], target[:], s.g.Basis)
}

// weightedUmeyama finds the similarity (scale, rotation, translation) that
// best maps src onto dst in the weighted least-squares sense, over the
// landmarks in basis. It follows MediaPipe's ProcrustesSolver: the rotation
// from the SVD of the weighted cross-covariance with the reflection removed,
// then the optimal scale, then the translation.
func weightedUmeyama(src, dst [][3]float64, basis []WeightedLandmark) (Pose, error) {
	var total float64
	var mu [3]float64
	for _, b := range basis {
		total += b.Weight
		for k := 0; k < 3; k++ {
			mu[k] += b.Weight * src[b.ID][k]
		}
	}
	if total <= 1e-9 {
		return Pose{}, errors.New("procrustes: total weight too small")
	}
	for k := range mu {
		mu[k] /= total
	}
	// Design matrix: sum of w * dst (src - mu)^T.
	var d [9]float64
	for _, b := range basis {
		s, t := src[b.ID], dst[b.ID]
		for r := 0; r < 3; r++ {
			for c := 0; c < 3; c++ {
				d[r*3+c] += b.Weight * t[r] * (s[c] - mu[c])
			}
		}
	}
	var svd mat.SVD
	if !svd.Factorize(mat.NewDense(3, 3, d[:]), mat.SVDFull) {
		return Pose{}, errors.New("procrustes: SVD failed")
	}
	var u, v mat.Dense
	svd.UTo(&u)
	svd.VTo(&v)
	if mat.Det(&u)*mat.Det(&v) < 0 {
		for r := 0; r < 3; r++ {
			u.Set(r, 2, -u.At(r, 2))
		}
	}
	var rot mat.Dense
	rot.Mul(&u, v.T())
	var p Pose
	for r := 0; r < 3; r++ {
		for c := 0; c < 3; c++ {
			p.R[r][c] = rot.At(r, c)
		}
	}
	var num, den float64
	for _, b := range basis {
		s, t := src[b.ID], dst[b.ID]
		cs := [3]float64{s[0] - mu[0], s[1] - mu[1], s[2] - mu[2]}
		for r := 0; r < 3; r++ {
			rc := p.R[r][0]*cs[0] + p.R[r][1]*cs[1] + p.R[r][2]*cs[2]
			num += b.Weight * rc * t[r]
			den += b.Weight * cs[r] * s[r]
		}
	}
	if den <= 1e-9 || num/den <= 1e-9 {
		return Pose{}, errors.New("procrustes: degenerate scale")
	}
	p.Scale = num / den
	for _, b := range basis {
		s, t := src[b.ID], dst[b.ID]
		for r := 0; r < 3; r++ {
			rs := p.R[r][0]*s[0] + p.R[r][1]*s[1] + p.R[r][2]*s[2]
			p.T[r] += b.Weight * (t[r] - p.Scale*rs)
		}
	}
	for r := range p.T {
		p.T[r] /= total
	}
	return p, nil
}
