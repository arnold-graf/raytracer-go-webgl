package track

// Sample is one tracked frame after calibration and filtering: what the clay
// layer consumes and tracks.bin records.
type Sample struct {
	TimeNs   int64
	Found    bool
	Presence float32
	// Raw are the blendshape model's weights; Calibrated are after the
	// calibration and the One Euro filter.
	Raw, Calibrated Weights
	// Pose is the fitted head pose in metric camera space (cm), unfiltered.
	// Head is filtered, with its rotation relative to the calibrated
	// neutral pose (identity at rest) and Pose's translation.
	Pose, Head [16]float32
}

// Pipeline turns tracker results into Samples.
type Pipeline struct {
	Cal    *Calibration
	smooth *Smoother
	lost   bool
}

// NewPipeline uses cal (nil: identity) and the plan's One Euro settings.
func NewPipeline(cal *Calibration) *Pipeline {
	if cal == nil {
		cal = IdentityCalibration()
	}
	return &Pipeline{Cal: cal, smooth: NewSmoother(EuroMinCutoff, EuroBeta), lost: true}
}

// Step converts one result taken at host time timeNs. While the face is lost
// the sample holds no weights and the filters restart when it returns.
func (p *Pipeline) Step(res *Result, timeNs int64, s *Sample) {
	*s = Sample{TimeNs: timeNs, Found: res.Found, Presence: res.Presence}
	if !res.Found {
		p.lost = true
		s.Pose, s.Head = identity4(), identity4()
		return
	}
	if p.lost {
		p.smooth.Reset()
		p.lost = false
	}
	s.Raw = res.Weights
	s.Pose = res.Pose.Matrix()
	p.Cal.Apply(&res.Weights, &s.Calibrated)
	head := p.Cal.Relative(res.Pose)
	head.Scale = 1
	p.smooth.Filter(&s.Calibrated, &head, float64(timeNs)/1e9)
	s.Head = head.Matrix()
}

func identity4() [16]float32 {
	return [16]float32{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1}
}
