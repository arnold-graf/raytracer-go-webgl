package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"raytracer/internal/clay"
	"raytracer/internal/clayapp"
	"raytracer/internal/platform"
	"raytracer/internal/session"
	"raytracer/internal/track"
)

// capture is M1's live capture: the camera, the microphone, the mirrored
// preview and the recorder.
type capture struct {
	cam *platform.Camera
	mic *platform.Mic

	sessions    string
	name        string
	recordVideo bool
	config      map[string]any

	rec atomic.Pointer[session.Recorder]
	// recMu serializes starting and stopping takes.
	recMu sync.Mutex
	takes int

	frame   platform.Frame
	rgba    []byte
	preview *ebiten.Image
	fps     rateMeter
	msg     string
	msgAt   time.Time
	lock    string
	lockAt  time.Time

	// tracker is nil with -no-track.
	tracker *liveTracker
	res     track.Result
	// big shows the preview at half the window width (P toggles).
	big bool
}

type rateMeter struct {
	n    int
	t0   time.Time
	rate float64
}

func (m *rateMeter) tick(now time.Time) {
	if m.t0.IsZero() {
		m.t0 = now
	}
	m.n++
	if d := now.Sub(m.t0); d >= time.Second {
		m.rate = float64(m.n) / d.Seconds()
		m.n, m.t0 = 0, now
	}
}

// openCapture asks for permission and opens the camera and the microphone.
func openCapture(camIndex int, sessions, name string, recordVideo bool, config map[string]any) (*capture, error) {
	c := &capture{sessions: sessions, name: name, recordVideo: recordVideo, config: config}
	log.Printf("capture: asking for camera and microphone access (answer the macOS prompt if one appears)")
	if err := platform.Authorize(platform.Video, 120*time.Second); err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	if err := platform.Authorize(platform.Audio, 120*time.Second); err != nil {
		return nil, fmt.Errorf("microphone: %w", err)
	}
	cam, err := platform.OpenCamera(camIndex, 1280, 720, 30, time.Second)
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	c.cam = cam
	mic, err := platform.OpenMic(64)
	if err != nil {
		cam.Close()
		return nil, fmt.Errorf("microphone: %w", err)
	}
	c.mic = mic
	camName, _ := cam.Info()
	rate, ch := mic.NativeFormat()
	log.Printf("capture: camera %q, microphone %.0f Hz x %d channels (delivered as 48 kHz mono)", camName, rate, ch)
	go c.pumpAudio()
	return c, nil
}

// pumpAudio drains the microphone and hands every buffer to the take being
// recorded, if any.
func (c *capture) pumpAudio() {
	for b := range c.mic.C {
		if r := c.rec.Load(); r != nil {
			r.Audio(b)
		}
	}
}

func (c *capture) startTake() error {
	c.recMu.Lock()
	defer c.recMu.Unlock()
	if c.rec.Load() != nil {
		return nil
	}
	name := c.name
	if name != "" && c.takes > 0 {
		name = fmt.Sprintf("%s-%d", c.name, c.takes+1)
	}
	dir := session.TakeDir(c.sessions, name, time.Now())
	var cam *platform.Camera
	if c.recordVideo {
		cam = c.cam
	}
	r, err := session.Start(dir, cam, c.mic, c.config)
	if err != nil {
		return err
	}
	if c.tracker != nil {
		if err := r.RecordTracks(c.tracker.Calibration(), track.ModelHashes()); err != nil {
			r.Stop()
			return err
		}
	}
	c.takes++
	c.rec.Store(r)
	c.note("recording " + dir)
	log.Printf("session: recording %s", dir)
	return nil
}

func (c *capture) stopTake() error {
	c.recMu.Lock()
	defer c.recMu.Unlock()
	r := c.rec.Swap(nil)
	if r == nil {
		return nil
	}
	m, err := r.Stop()
	if err != nil {
		c.note("recording failed: " + err.Error())
		return err
	}
	summary := fmt.Sprintf("saved %s", r.Dir)
	if m.Audio != nil {
		summary += fmt.Sprintf("  audio %.1f s", float64(m.Audio.Samples)/float64(m.Audio.Rate))
	}
	if m.Video != nil {
		summary += fmt.Sprintf("  video %d frames (%d dropped)", m.Video.Frames, m.Video.Dropped)
	}
	if m.Tracks != nil {
		summary += fmt.Sprintf("  tracks %d (%d dropped)", m.Tracks.Records, m.Tracks.Dropped)
	}
	c.note(summary)
	log.Printf("session: %s", summary)
	return nil
}

func (c *capture) note(s string) { c.msg, c.msgAt = s, time.Now() }

// update handles R (toggle recording), P (preview size), C (calibrate), and
// Space / Backspace during the calibration.
func (c *capture) update() error {
	if inpututil.IsKeyJustPressed(ebiten.KeyP) {
		c.big = !c.big
	}
	if c.tracker != nil {
		if inpututil.IsKeyJustPressed(ebiten.KeyC) {
			c.tracker.Calibrate()
		}
		if inpututil.IsKeyJustPressed(ebiten.KeySpace) {
			c.tracker.CalibrateRecord()
		}
		if inpututil.IsKeyJustPressed(ebiten.KeyBackspace) {
			c.tracker.CalibrateCancel()
		}
	}
	if inpututil.IsKeyJustPressed(ebiten.KeyR) {
		if c.rec.Load() != nil {
			return c.stopTake()
		}
		return c.startTake()
	}
	return nil
}

// overlay draws the mirrored camera preview in the top-right corner.
func (c *capture) overlay(screen *ebiten.Image) {
	if c.cam.Latest(&c.frame) {
		c.fps.tick(time.Now())
		if c.preview == nil || c.preview.Bounds().Dx() != c.frame.W || c.preview.Bounds().Dy() != c.frame.H {
			c.preview = ebiten.NewImage(c.frame.W, c.frame.H)
		}
		if cap(c.rgba) < len(c.frame.Pix) {
			c.rgba = make([]byte, len(c.frame.Pix))
		}
		rgba := c.rgba[:len(c.frame.Pix)]
		for i := 0; i < len(rgba); i += 4 {
			rgba[i], rgba[i+1], rgba[i+2], rgba[i+3] = c.frame.Pix[i+2], c.frame.Pix[i+1], c.frame.Pix[i], 255
		}
		if c.tracker != nil {
			c.tracker.Latest(&c.res)
			drawLandmarks(rgba, c.frame.W, c.frame.H, &c.res)
		}
		c.preview.WritePixels(rgba)
	}
	if c.preview == nil {
		return
	}
	sw := float64(screen.Bounds().Dx())
	pw := sw * 0.28
	if c.big {
		pw = sw * 0.5
	}
	s := pw / float64(c.preview.Bounds().Dx())
	op := &ebiten.DrawImageOptions{}
	// Mirrored for the performer only; the tracker and video.mov see the
	// camera's own image.
	op.GeoM.Scale(-s, s)
	op.GeoM.Translate(sw-8, 8)
	op.Filter = ebiten.FilterLinear
	screen.DrawImage(c.preview, op)
}

func (c *capture) status() []string {
	// Info syncs with the camera queue; asking every Draw could stall one
	// behind a frame copy.
	if time.Since(c.lockAt) > time.Second {
		_, c.lock = c.cam.Info()
		c.lockAt = time.Now()
	}
	lines := []string{fmt.Sprintf("camera %.0f fps (%s)  mic %s", c.fps.rate, c.lock, levelBar(c.mic.Level()))}
	if c.tracker != nil {
		lines = append(lines, c.tracker.status()...)
	}
	if r := c.rec.Load(); r != nil {
		lines = append(lines, "REC  "+r.Dir+"   (R stops)")
	} else {
		lines = append(lines, "R records a take, C calibrates, P resizes the preview")
	}
	if c.msg != "" && time.Since(c.msgAt) < 6*time.Second {
		lines = append(lines, c.msg)
	}
	return lines
}

func levelBar(rms float32) string {
	n := int(rms * 60)
	if n > 20 {
		n = 20
	}
	return "[" + strings.Repeat("#", n) + strings.Repeat(".", 20-n) + "]"
}

func (c *capture) close() {
	if c.tracker != nil {
		c.tracker.close()
	}
	if err := c.stopTake(); err != nil {
		log.Printf("session: %v", err)
	}
	c.mic.Close()
	c.cam.Close()
}

// startTracking loads the tracker, feeds its samples to the take being
// recorded and starts it.
func (c *capture) startTracking(prov track.Provider, fovY float64) error {
	t, err := newTracker(c.cam, prov, fovY)
	if err != nil {
		return err
	}
	t.OnSample = func(s *track.Sample) {
		if r := c.rec.Load(); r != nil {
			r.Track(s)
		}
	}
	c.tracker = t
	t.start()
	return nil
}

// hook wires the capture into the game; with a tracker, the tracked face
// drives the head, mirrored (as the performer sees themselves in a mirror)
// unless mirror is false. tracks.bin always keeps the unmirrored face.
func (c *capture) hook(g *clayapp.Game, mirror bool) {
	if c.tracker != nil {
		if mirror {
			g.SetSource(func(t float64) clay.Frame { return clay.Mirror(c.tracker.Frame(t)) })
		} else {
			g.SetSource(c.tracker.Frame)
		}
	}
	g.OnUpdate = c.update
	g.Overlay = c.overlay
	g.Status = c.status
}

// runCaptureTest is `clayface capturetest`: capture and record one take for
// seconds without a window, then print what was written. It checks the
// permission prompts, the camera, the microphone and the recorder in one go.
func runCaptureTest(camIndex int, sessions string, seconds float64) error {
	config := map[string]any{"args": os.Args[1:], "camera": camIndex, "record_video": true, "capturetest": true}
	c, err := openCapture(camIndex, sessions, "capturetest", true, config)
	if err != nil {
		return err
	}
	defer c.close()
	var f platform.Frame
	start := time.Now()
	for !c.cam.Latest(&f) {
		if time.Since(start) > 10*time.Second {
			return fmt.Errorf("no camera frame within 10 s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	log.Printf("capturetest: first camera frame %dx%d after %.2f s", f.W, f.H, time.Since(start).Seconds())
	if err := c.startTake(); err != nil {
		return err
	}
	time.Sleep(time.Duration(seconds * float64(time.Second)))
	if err := c.stopTake(); err != nil {
		return err
	}
	_, lock := c.cam.Info()
	log.Printf("capturetest: exposure lock: %s; mic level %.4f; mic buffers dropped at the shim %d", lock, c.mic.Level(), c.mic.Dropped())
	return nil
}
