package track

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"raytracer/internal/clay"
)

// GainThreshold is how far above its neutral baseline a channel must peak
// during the range pass to get a gain. The guided poses exercise only some
// channels; one that barely moved would otherwise get a huge gain and
// amplify noise.
const GainThreshold = 0.3

// Calibration maps one performer's raw weights to about [0, 1] per channel,
// and records their neutral head pose.
type Calibration struct {
	Created time.Time `json:"created"`
	// Channels names each index of Baseline and Gain, so a file survives a
	// change of channel order.
	Channels []string                  `json:"channels"`
	Baseline [clay.NumChannels]float32 `json:"baseline"`
	Gain     [clay.NumChannels]float32 `json:"gain"`
	// NeutralQ is the head rotation at rest in camera space, as a quaternion
	// (w, x, y, z).
	NeutralQ [4]float64 `json:"neutral_rotation"`
}

// Identity calibration: no baseline, unit gain, the camera's axes as neutral.
func IdentityCalibration() *Calibration {
	c := &Calibration{NeutralQ: [4]float64{1, 0, 0, 0}}
	for i := range c.Gain {
		c.Gain[i] = 1
	}
	c.Channels = channelNames()
	return c
}

func channelNames() []string {
	names := make([]string, clay.NumChannels)
	for i := range names {
		names[i] = clay.Channel(i).String()
	}
	return names
}

// Apply subtracts the baseline, applies the gain and clamps to [0, 1].
func (c *Calibration) Apply(raw *Weights, out *Weights) {
	for i := range raw {
		v := (raw[i] - c.Baseline[i]) * c.Gain[i]
		out[i] = min(max(v, 0), 1)
	}
}

// Relative returns p's rotation relative to the neutral head pose (identity
// when the performer is at rest), with p's translation unchanged.
func (c *Calibration) Relative(p Pose) Pose {
	n := matFromQuat(c.NeutralQ)
	var r [3][3]float64
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			// R * N^T
			r[i][j] = p.R[i][0]*n[j][0] + p.R[i][1]*n[j][1] + p.R[i][2]*n[j][2]
		}
	}
	p.R = r
	return p
}

// CalibrationPath is ~/.config/clayface/calibration.json.
func CalibrationPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "clayface", "calibration.json"), nil
}

// Save writes c to path.
func (c *Calibration) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// LoadCalibration reads a calibration file, remapping channels by name.
func LoadCalibration(path string) (*Calibration, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f Calibration
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c := IdentityCalibration()
	c.Created, c.NeutralQ = f.Created, f.NeutralQ
	for i, name := range f.Channels {
		ch, ok := clay.ChannelByName(name)
		if !ok || i >= len(f.Baseline) {
			continue
		}
		c.Baseline[ch], c.Gain[ch] = f.Baseline[i], f.Gain[i]
	}
	return c, nil
}

// CalibStep is one pose of the guided calibration. Seconds is how long it is
// recorded once the performer presses the key.
type CalibStep struct {
	Name, Prompt string
	Seconds      float64
}

// CalibSteps: the neutral face, then the guided extremes. Each waits for the
// performer to get into the pose and press the key, then records it.
var CalibSteps = []CalibStep{
	{"neutral", "Relax your face and look at the camera", 1.5},
	{"smile", "Smile as wide as you can", 1},
	{"jaw", "Open your jaw wide", 1},
	{"brows", "Raise your eyebrows", 1},
	{"frown", "Frown", 1},
	{"pucker", "Pucker your lips", 1},
	{"blink", "Close both eyes", 1},
}

// Calibrator runs the guided calibration over tracked frames. Each step
// waits for Record, records for the step's duration, and moves on; losing
// the face while recording discards that step's frames and waits for Record
// again.
type Calibrator struct {
	step      int
	recording bool
	recStart  float64
	note      string

	// This step's frames, merged into the totals when it completes.
	stepN    int
	stepSum  [clay.NumChannels]float64
	stepPeak [clay.NumChannels]float32
	stepQ    [4]float64

	n      int
	sum    [clay.NumChannels]float64
	peak   [clay.NumChannels]float32
	qsum   [4]float64
	failed string
	result *Calibration
}

// NewCalibrator starts at the first step, waiting for Record.
func NewCalibrator() *Calibrator {
	c := &Calibrator{}
	for i := range c.peak {
		c.peak[i] = -1
	}
	return c
}

// Record starts recording the current step at time t (seconds), if it is
// not recording already.
func (c *Calibrator) Record(t float64) {
	if c.Done() || c.recording {
		return
	}
	c.recording, c.recStart, c.note = true, t, ""
	c.stepN, c.stepSum, c.stepQ = 0, [clay.NumChannels]float64{}, [4]float64{}
	for i := range c.stepPeak {
		c.stepPeak[i] = -1
	}
}

// Cancel abandons the calibration.
func (c *Calibrator) Cancel() {
	if !c.Done() {
		c.failed = "cancelled"
	}
}

// Feed adds one tracked frame at time t (seconds).
func (c *Calibrator) Feed(raw *Weights, p Pose, found bool, t float64) {
	if c.Done() || !c.recording {
		return
	}
	s := CalibSteps[c.step]
	if !found {
		c.recording = false
		c.note = "face lost, try again"
		return
	}
	c.stepN++
	if s.Name == "neutral" {
		for i := range raw {
			c.stepSum[i] += float64(raw[i])
		}
		q := quatFromMat(p.R)
		if q[0]*c.stepQ[0]+q[1]*c.stepQ[1]+q[2]*c.stepQ[2]+q[3]*c.stepQ[3] < 0 {
			for i := range q {
				q[i] = -q[i]
			}
		}
		for i := range q {
			c.stepQ[i] += q[i]
		}
	} else {
		for i := range raw {
			c.stepPeak[i] = max(c.stepPeak[i], raw[i])
		}
	}
	if t-c.recStart < s.Seconds {
		return
	}
	// The step is complete: keep its frames and move on.
	c.recording = false
	if s.Name == "neutral" {
		c.n, c.sum, c.qsum = c.stepN, c.stepSum, c.stepQ
	} else {
		for i := range c.peak {
			c.peak[i] = max(c.peak[i], c.stepPeak[i])
		}
	}
	c.step++
	if c.step == len(CalibSteps) {
		c.finish()
	}
}

func (c *Calibrator) finish() {
	if c.n == 0 {
		c.failed = "no neutral frames"
		return
	}
	r := IdentityCalibration()
	r.Created = time.Now()
	for i := range r.Baseline {
		r.Baseline[i] = float32(c.sum[i] / float64(c.n))
		if d := c.peak[i] - r.Baseline[i]; d >= GainThreshold {
			r.Gain[i] = 1 / d
		}
	}
	// Channel 0 (_neutral) drives nothing; leave it raw.
	r.Baseline[clay.Neutral], r.Gain[clay.Neutral] = 0, 1
	var n float64
	for _, v := range c.qsum {
		n += v * v
	}
	n = math.Sqrt(n)
	for i := range r.NeutralQ {
		r.NeutralQ[i] = c.qsum[i] / n
	}
	c.result = r
}

// Done reports that the calibration finished, failed or was cancelled.
func (c *Calibrator) Done() bool { return c.result != nil || c.failed != "" }

// Result returns the calibration, or the reason it failed.
func (c *Calibrator) Result() (*Calibration, error) {
	if c.failed != "" {
		return nil, fmt.Errorf("calibration: %s", c.failed)
	}
	return c.result, nil
}

// Prompt is what to show the performer at time t (seconds), on two lines.
func (c *Calibrator) Prompt(t float64) string {
	if c.Done() {
		return ""
	}
	s := CalibSteps[c.step]
	head := fmt.Sprintf("CALIBRATING %d/%d: %s", c.step+1, len(CalibSteps), s.Prompt)
	if c.recording {
		return fmt.Sprintf("%s\nHOLD IT... %.1f s", head, max(0, s.Seconds-(t-c.recStart)))
	}
	msg := head + "\nthen press SPACE  (BACKSPACE cancels)"
	if c.note != "" {
		msg += "  -- " + c.note
	}
	return msg
}
