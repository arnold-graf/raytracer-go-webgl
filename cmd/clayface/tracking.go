package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"raytracer/internal/clay"
	"raytracer/internal/platform"
	"raytracer/internal/track"
)

// liveTracker runs the face tracker on the newest camera frame, on its own
// goroutine, then calibration and filtering (track.Pipeline). It keeps the
// latest result for the overlay and the latest sample for the head, and
// hands every sample to OnSample (the recorder). A slow frame makes it skip
// camera frames, never queue them.
type liveTracker struct {
	cam  *platform.Camera
	tr   *track.Tracker
	pipe *track.Pipeline

	// OnSample, set before start, gets every sample on the tracker
	// goroutine. It must not block.
	OnSample func(*track.Sample)

	calReq, calRecord, calCancel atomic.Bool

	mu     sync.Mutex
	latest track.Result
	sample track.Sample
	stats  trackStats
	cal    *track.Calibration

	stop chan struct{}
	done chan struct{}
}

type trackStats struct {
	fps            float64
	detMs, meshMs  float64 // exponential moving averages
	bsMs           float64
	searching      bool
	lastReacquired string
	calPrompt      string
	calNote        string
}

// newTracker loads the models and the saved calibration, if any.
func newTracker(cam *platform.Camera, prov track.Provider, fovY float64) (*liveTracker, error) {
	tr, err := track.NewTracker(prov)
	if err != nil {
		return nil, err
	}
	tr.SetFovY(fovY)
	var cal *track.Calibration
	note := "not calibrated: press C"
	if p, err := track.CalibrationPath(); err == nil {
		switch c, err := track.LoadCalibration(p); {
		case err == nil:
			cal = c
			note = "calibrated " + c.Created.Format("2006-01-02 15:04") + " (C recalibrates)"
			log.Printf("track: calibration from %s", p)
		case errors.Is(err, fs.ErrNotExist):
		default:
			log.Printf("track: %v (ignored)", err)
		}
	}
	t := &liveTracker{cam: cam, tr: tr, pipe: track.NewPipeline(cal), stop: make(chan struct{}), done: make(chan struct{})}
	t.cal = t.pipe.Cal
	t.stats.calNote = note
	log.Printf("track: face detector, mesh and blendshapes loaded (%s)", prov)
	return t, nil
}

func (t *liveTracker) start() { go t.run() }

// Calibrate starts the guided calibration on the next frame.
func (t *liveTracker) Calibrate() { t.calReq.Store(true) }

// CalibrateRecord records the current calibration pose (Space).
func (t *liveTracker) CalibrateRecord() { t.calRecord.Store(true) }

// CalibrateCancel abandons the calibration (Backspace).
func (t *liveTracker) CalibrateCancel() { t.calCancel.Store(true) }

// Calibration returns the calibration in use.
func (t *liveTracker) Calibration() *track.Calibration {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cal
}

func (t *liveTracker) run() {
	defer close(t.done)
	var f platform.Frame
	var res track.Result
	var smp track.Sample
	var meter rateMeter
	var st trackStats
	t.mu.Lock()
	st = t.stats
	t.mu.Unlock()
	st.searching = true
	var lostAt time.Time
	var calib *track.Calibrator
	searchFrames := 0
	for {
		select {
		case <-t.stop:
			return
		default:
		}
		if !t.cam.Latest(&f) {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		if err := t.tr.Process(f.Pix, f.W, f.H, &res); err != nil {
			log.Printf("track: %v", err)
			time.Sleep(100 * time.Millisecond)
			continue
		}
		res.Seq, res.HostNs, res.W, res.H = f.Seq, f.HostNs, f.W, f.H
		tsec := float64(f.HostNs) / 1e9

		if t.calReq.Swap(false) {
			calib = track.NewCalibrator()
			st.calNote = ""
			log.Printf("track: calibrating")
		}
		record, cancel := t.calRecord.Swap(false), t.calCancel.Swap(false)
		if calib != nil {
			if cancel {
				calib.Cancel()
			} else if record {
				calib.Record(tsec)
			}
			calib.Feed(&res.Weights, res.Pose, res.Found, tsec)
			st.calPrompt = calib.Prompt(tsec)
			if calib.Done() {
				st.calPrompt = ""
				if c, err := calib.Result(); err != nil {
					st.calNote = err.Error() + " (C retries)"
					log.Printf("track: %v", err)
				} else {
					t.pipe.Cal = c
					t.mu.Lock()
					t.cal = c
					t.mu.Unlock()
					st.calNote = "calibrated just now (C recalibrates)"
					if p, err := track.CalibrationPath(); err == nil {
						if err := c.Save(p); err != nil {
							log.Printf("track: saving calibration: %v", err)
						} else {
							log.Printf("track: calibration saved to %s", p)
						}
					}
					logGains(c)
				}
				calib = nil
			}
		}

		t.pipe.Step(&res, f.HostNs, &smp)
		if t.OnSample != nil {
			t.OnSample(&smp)
		}

		now := time.Now()
		meter.tick(now)
		st.fps = meter.rate
		ema := func(avg *float64, d time.Duration) {
			ms := float64(d.Microseconds()) / 1000
			if *avg == 0 {
				*avg = ms
			} else {
				*avg += 0.1 * (ms - *avg)
			}
		}
		if res.Detected {
			ema(&st.detMs, res.DetectTime)
		}
		ema(&st.meshMs, res.MeshTime)
		if res.Found {
			ema(&st.bsMs, res.BlendTime+res.PoseTime)
		}
		switch {
		case res.Found && st.searching:
			st.searching = false
			if !lostAt.IsZero() {
				st.lastReacquired = fmt.Sprintf("found again after %.0f ms lost, %d detector frames", float64(now.Sub(lostAt).Milliseconds()), searchFrames)
				log.Printf("track: %s", st.lastReacquired)
			} else {
				log.Printf("track: face found")
			}
		case !res.Found && !st.searching:
			st.searching = true
			lostAt, searchFrames = now, 0
			log.Printf("track: face lost")
		}
		if st.searching {
			searchFrames++
		}
		t.mu.Lock()
		t.latest = res
		t.sample = smp
		t.stats = st
		t.mu.Unlock()
	}
}

func logGains(c *track.Calibration) {
	n := 0
	for i, g := range c.Gain {
		if g != 1 {
			n++
			log.Printf("track:   %-20s baseline %.3f gain %.2f", clay.Channel(i), c.Baseline[i], g)
		}
	}
	log.Printf("track: %d channels got a gain; the rest keep 1 (peak under %.1f above neutral)", n, track.GainThreshold)
}

// Latest copies the newest result into dst.
func (t *liveTracker) Latest(dst *track.Result) {
	t.mu.Lock()
	*dst = t.latest
	t.mu.Unlock()
}

// Frame is the clay frame for the newest sample: calibrated, filtered
// weights and the neutral-relative head rotation, unheld until M4's clay
// layer. Without a face it is the rest pose.
func (t *liveTracker) Frame(float64) clay.Frame {
	t.mu.Lock()
	s := t.sample
	t.mu.Unlock()
	f := clay.NeutralFrame()
	if s.Found {
		f.Weights = s.Calibrated
		f.Head = clay.HeadFromCamera(s.Head)
	}
	return f
}

func (t *liveTracker) status() []string {
	t.mu.Lock()
	st, s := t.stats, t.sample
	t.mu.Unlock()
	state := "tracking"
	if st.searching {
		state = "searching"
	}
	lines := []string{fmt.Sprintf("track %.0f fps %s  mesh %.1f  shapes+pose %.1f  detect %.1f ms", st.fps, state, st.meshMs, st.bsMs, st.detMs)}
	if st.lastReacquired != "" {
		lines = append(lines, st.lastReacquired)
	}
	if s.Found {
		p := track.PoseFromMatrix(s.Head)
		y, pi, r := p.YawPitchRoll()
		deg := 180 / math.Pi
		lines = append(lines,
			fmt.Sprintf("head yaw %+5.1f  pitch %+5.1f  roll %+5.1f deg  %.0f cm", y*deg, pi*deg, r*deg, -p.T[2]),
			fmt.Sprintf("jaw %.2f  smile %.2f/%.2f  blink %.2f/%.2f",
				s.Calibrated[clay.JawOpen], s.Calibrated[clay.MouthSmileLeft], s.Calibrated[clay.MouthSmileRight],
				s.Calibrated[clay.EyeBlinkLeft], s.Calibrated[clay.EyeBlinkRight]))
	}
	if st.calPrompt != "" {
		lines = append(lines, st.calPrompt)
	} else if st.calNote != "" {
		lines = append(lines, st.calNote)
	}
	return lines
}

func (t *liveTracker) close() {
	close(t.stop)
	<-t.done
	t.tr.Close()
}

// drawLandmarks paints res's landmarks as dots into an RGBA image of the
// camera frame's size.
func drawLandmarks(rgba []byte, w, h int, res *track.Result) {
	if !res.Found || res.W != w || res.H != h {
		return
	}
	for _, p := range res.Landmarks {
		cx, cy := int(p[0]), int(p[1])
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				x, y := cx+dx, cy+dy
				if x < 0 || y < 0 || x >= w || y >= h {
					continue
				}
				i := (y*w + x) * 4
				rgba[i], rgba[i+1], rgba[i+2] = 40, 255, 90
			}
		}
	}
}
