package track

import "time"

// MinPresence is the face mesh presence score below which tracking is lost
// and the detector takes over again (MediaPipe's min_face_presence default).
const MinPresence = 0.5

// Result is one tracked camera frame.
type Result struct {
	// Seq and HostNs identify the camera frame the result belongs to.
	Seq    uint64
	HostNs int64
	W, H   int

	Found     bool
	Landmarks Landmarks
	Presence  float32
	// ROI is the crop the mesh ran on.
	ROI Rect
	// Detected reports that the detector ran on this frame, i.e. the
	// tracker was not following a face from the previous frame (or
	// DetectEveryFrame is set).
	Detected bool

	DetectTime, MeshTime time.Duration
}

// Tracker follows one face across frames the way MediaPipe's video mode
// does: the detector runs only until a face is found, then each frame's
// landmarks give the next frame's ROI.
type Tracker struct {
	det  *Detector
	mesh *Mesh

	// DetectEveryFrame derives every ROI from a fresh detection, like
	// MediaPipe's image mode. The landmark check uses it to compare stage
	// by stage without tracking history.
	DetectEveryFrame bool

	tracking bool
	roi      Rect
}

// NewTracker loads both models.
func NewTracker(prov Provider) (*Tracker, error) {
	det, err := NewDetector(prov)
	if err != nil {
		return nil, err
	}
	mesh, err := NewMesh(prov)
	if err != nil {
		det.Close()
		return nil, err
	}
	return &Tracker{det: det, mesh: mesh}, nil
}

// Reset forgets the tracked face.
func (t *Tracker) Reset() { t.tracking = false }

// Process tracks one BGRA frame into res. Seq, HostNs, W and H are left to
// the caller.
func (t *Tracker) Process(pix []byte, w, h int, res *Result) error {
	res.Found, res.Detected, res.Presence = false, false, 0
	res.DetectTime, res.MeshTime = 0, 0
	for attempt := 0; attempt < 2; attempt++ {
		if !t.tracking || t.DetectEveryFrame {
			t0 := time.Now()
			d, ok, err := t.det.Detect(pix, w, h)
			res.DetectTime += time.Since(t0)
			res.Detected = true
			if err != nil {
				return err
			}
			if !ok {
				t.tracking = false
				return nil
			}
			t.roi = d.ROI()
		}
		t0 := time.Now()
		p, err := t.mesh.Run(pix, w, h, t.roi, &res.Landmarks)
		res.MeshTime += time.Since(t0)
		if err != nil {
			return err
		}
		res.Presence, res.ROI = p, t.roi
		if p >= MinPresence {
			res.Found = true
			t.tracking = true
			t.roi = res.Landmarks.ROI()
			return nil
		}
		// Lost. If this frame was tracked, look for the face again right
		// away rather than a frame later.
		wasTracking := t.tracking && !res.Detected
		t.tracking = false
		if !wasTracking {
			return nil
		}
	}
	return nil
}

// Close releases the models.
func (t *Tracker) Close() {
	t.det.Close()
	t.mesh.Close()
}
