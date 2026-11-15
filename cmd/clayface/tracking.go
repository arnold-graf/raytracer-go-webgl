package main

import (
	"fmt"
	"log"
	"sync"
	"time"

	"raytracer/internal/platform"
	"raytracer/internal/track"
)

// liveTracker runs the face tracker on the newest camera frame, on its own
// goroutine, and keeps the latest result for the overlay. A slow frame makes
// it skip camera frames, never queue them.
type liveTracker struct {
	cam *platform.Camera
	tr  *track.Tracker

	mu     sync.Mutex
	latest track.Result
	stats  trackStats

	stop chan struct{}
	done chan struct{}
}

type trackStats struct {
	fps            float64
	detMs, meshMs  float64 // exponential moving averages
	searching      bool
	lastReacquired string
}

func startTracker(cam *platform.Camera, prov track.Provider) (*liveTracker, error) {
	tr, err := track.NewTracker(prov)
	if err != nil {
		return nil, err
	}
	t := &liveTracker{cam: cam, tr: tr, stop: make(chan struct{}), done: make(chan struct{})}
	log.Printf("track: face detector and mesh loaded (%s)", prov)
	go t.run()
	return t, nil
}

func (t *liveTracker) run() {
	defer close(t.done)
	var f platform.Frame
	var res track.Result
	var meter rateMeter
	var st trackStats
	st.searching = true
	var lostAt time.Time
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
		t.stats = st
		t.mu.Unlock()
	}
}

// Latest copies the newest result into dst.
func (t *liveTracker) Latest(dst *track.Result) {
	t.mu.Lock()
	*dst = t.latest
	t.mu.Unlock()
}

func (t *liveTracker) status() string {
	t.mu.Lock()
	st := t.stats
	t.mu.Unlock()
	state := "tracking"
	if st.searching {
		state = "searching"
	}
	s := fmt.Sprintf("track %.0f fps %s  mesh %.1f ms  detector %.1f ms", st.fps, state, st.meshMs, st.detMs)
	if st.lastReacquired != "" {
		s += "  (" + st.lastReacquired + ")"
	}
	return s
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
		cx, cy := int(p[0]+0.5), int(p[1]+0.5)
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
