package track

import "math"

// NumLandmarks is Face Mesh V2's landmark count (468 face points + 10 iris).
const NumLandmarks = 478

// Landmark indices MediaPipe uses to derive the tracking ROI's roll: the
// outer corners of the subject's right and left eyes.
const (
	lmRightEyeOuter = 33
	lmLeftEyeOuter  = 263
)

const meshInput = 256

// Landmarks are in camera pixels; Z is depth relative to the face centre, in
// the same pixel units (smaller is closer to the camera).
type Landmarks [NumLandmarks][3]float32

// ROI is the tracking crop for the next frame, derived from these landmarks
// as MediaPipe's face_landmarks_to_roi does: the landmarks' bounding box,
// rolled by the eye-corner line, scaled 1.5 and squared.
func (l *Landmarks) ROI() Rect {
	minX, minY := math.Inf(1), math.Inf(1)
	maxX, maxY := math.Inf(-1), math.Inf(-1)
	for _, p := range l {
		x, y := float64(p[0]), float64(p[1])
		minX, maxX = math.Min(minX, x), math.Max(maxX, x)
		minY, maxY = math.Min(minY, y), math.Max(maxY, y)
	}
	a, b := l[lmRightEyeOuter], l[lmLeftEyeOuter]
	return rectFromBox(minX, minY, maxX, maxY, float64(a[0]), float64(a[1]), float64(b[0]), float64(b[1]))
}

// Mesh runs Face Mesh V2 on a 256x256 ROI crop normalized to [0, 1].
type Mesh struct {
	n *net
}

// NewMesh loads face_landmarks_detector.onnx.
func NewMesh(prov Provider) (*Mesh, error) {
	n, err := newNet("face_landmarks_detector.onnx", prov, 0,
		[]tensorSpec{{"input_12", []int64{1, meshInput, meshInput, 3}}},
		[]tensorSpec{{"Identity", []int64{1, 1, 1, NumLandmarks * 3}}, {"Identity_1", []int64{1, 1, 1, 1}}, {"Identity_2", []int64{1, 1}}})
	if err != nil {
		return nil, err
	}
	return &Mesh{n: n}, nil
}

// Run crops roi, infers, and writes the landmarks in camera pixels into dst.
// It returns the face presence score in [0, 1].
func (m *Mesh) Run(pix []byte, w, h int, roi Rect, dst *Landmarks) (float32, error) {
	Warp(pix, w, h, roi, meshInput, m.n.inputs[0].GetData(), 0, 1, BorderReplicate)
	if err := m.n.Run(); err != nil {
		return 0, err
	}
	raw := m.n.outputs[0].GetData()
	zs := float32(roi.W / meshInput)
	for i := range dst {
		x, y := roi.ToImage(float64(raw[3*i])/meshInput, float64(raw[3*i+1])/meshInput)
		dst[i] = [3]float32{float32(x), float32(y), raw[3*i+2] * zs}
	}
	logit := float64(m.n.outputs[1].GetData()[0])
	return float32(1 / (1 + math.Exp(-logit))), nil
}

// Close releases the model.
func (m *Mesh) Close() { m.n.Destroy() }
