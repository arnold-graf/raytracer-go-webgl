// Package session records clayface takes: one folder per take with the
// microphone's audio.wav, the webcam's video.mov and meta.json, aligned on
// host time. From M3 on it also gets tracks.bin and clay.bin. See the plan's
// "Capture and recording".
package session

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"raytracer/internal/platform"
	"raytracer/internal/track"
)

// Version is meta.json's format version.
const Version = 1

// Meta is meta.json.
type Meta struct {
	Version int       `json:"version"`
	Created time.Time `json:"created"`
	// Config is the command line and settings the take was recorded with.
	Config map[string]any `json:"config"`
	// StartHostNs and StopHostNs bracket the recording on host time.
	StartHostNs int64      `json:"start_host_ns"`
	StopHostNs  int64      `json:"stop_host_ns"`
	Audio       *AudioMeta `json:"audio,omitempty"`
	Video       *VideoMeta `json:"video,omitempty"`
	// VideoMinusAudioMs is the first video frame's host time minus the first
	// audio sample's: where video.mov's t = 0 sits on audio.wav's timeline.
	VideoMinusAudioMs *float64    `json:"video_minus_audio_ms,omitempty"`
	Tracks            *TracksMeta `json:"tracks,omitempty"`
}

// TracksMeta describes tracks.bin, the calibration the calibrated weights
// used, and the models that tracked them.
type TracksMeta struct {
	File        string             `json:"file"`
	Version     int                `json:"version"`
	Records     int64              `json:"records"`
	FirstHostNs int64              `json:"first_host_ns"`
	Dropped     int64              `json:"dropped_records"`
	Calibration *track.Calibration `json:"calibration"`
	// Models maps each model file to its SHA-256 (assets/models/face/SHA256SUMS).
	Models map[string]string `json:"models,omitempty"`
}

// AudioMeta describes audio.wav.
type AudioMeta struct {
	File           string  `json:"file"`
	Rate           int     `json:"rate"`
	FirstHostNs    int64   `json:"first_sample_host_ns"`
	Samples        int64   `json:"samples"`
	NativeRate     float64 `json:"native_rate"`
	NativeChannels int     `json:"native_channels"`
	// Dropped buffers, at the shim (its channel was full) and here (the
	// writer's was).
	DroppedShim     int64 `json:"dropped_buffers_shim"`
	DroppedRecorder int64 `json:"dropped_buffers_recorder"`
	// Gaps counts places where a buffer's host time was more than half a
	// buffer away from where the samples before it ended; GapMaxMs is the
	// largest.
	Gaps     int     `json:"gaps"`
	GapMaxMs float64 `json:"gap_max_ms"`
}

// VideoMeta describes video.mov.
type VideoMeta struct {
	File        string `json:"file"`
	Camera      string `json:"camera"`
	Lock        string `json:"exposure_lock"`
	FirstHostNs int64  `json:"first_frame_host_ns"`
	Frames      int64  `json:"frames"`
	Dropped     int64  `json:"dropped_frames"`
}

// TakeDir picks sessions/<date>_<hhmm>_<name> under root. An empty name
// numbers the take after the ones already recorded today (take01, take02, ...).
func TakeDir(root, name string, now time.Time) string {
	day := now.Format("2006-01-02")
	if name == "" {
		n := 1
		if ents, err := os.ReadDir(root); err == nil {
			for _, e := range ents {
				if e.IsDir() && strings.HasPrefix(e.Name(), day+"_") {
					n++
				}
			}
		}
		name = fmt.Sprintf("take%02d", n)
	}
	return filepath.Join(root, fmt.Sprintf("%s_%s_%s", day, now.Format("1504"), name))
}

// Recorder records one take. Audio arrives through Audio (non-blocking:
// buffers it cannot take are counted, never waited for); the camera writes
// video.mov itself.
type Recorder struct {
	Dir  string
	meta Meta
	cam  *platform.Camera
	mic  *platform.Mic

	audio chan platform.MicBuffer
	done  chan error

	tracks     chan track.Sample
	tracksDone chan error
	droppedTrk int64

	mu         sync.Mutex
	droppedRec int64
	stopped    bool
}

// Start creates dir and begins recording from cam (nil: no video) and audio
// fed through Audio. config goes into meta.json as is.
func Start(dir string, cam *platform.Camera, mic *platform.Mic, config map[string]any) (*Recorder, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r := &Recorder{
		Dir:   dir,
		cam:   cam,
		mic:   mic,
		audio: make(chan platform.MicBuffer, 512), // ~11 s of 1024-frame buffers
		done:  make(chan error, 1),
		meta: Meta{
			Version: Version, Created: time.Now(), Config: config,
			StartHostNs: platform.HostNowNs(),
		},
	}
	if mic != nil {
		wav, err := CreateWAV(filepath.Join(dir, "audio.wav"), platform.MicRate)
		if err != nil {
			return nil, err
		}
		rate, ch := mic.NativeFormat()
		r.meta.Audio = &AudioMeta{File: "audio.wav", Rate: platform.MicRate, NativeRate: rate, NativeChannels: ch}
		go r.writeAudio(wav)
	} else {
		r.done <- nil
	}
	if cam != nil {
		if err := cam.StartRecording(filepath.Join(dir, "video.mov")); err != nil {
			r.stopAudio()
			return nil, err
		}
	}
	return r, nil
}

// RecordTracks adds tracks.bin to the take. Call it right after Start, before
// the first Track.
func (r *Recorder) RecordTracks(cal *track.Calibration, models map[string]string) error {
	w, err := CreateTracks(filepath.Join(r.Dir, "tracks.bin"))
	if err != nil {
		return err
	}
	r.meta.Tracks = &TracksMeta{File: "tracks.bin", Version: TracksVersion, Calibration: cal, Models: models}
	r.tracks = make(chan track.Sample, 256) // ~8 s at 30 fps
	r.tracksDone = make(chan error, 1)
	go func() {
		var err error
		for s := range r.tracks {
			if err == nil {
				if w.Records() == 0 {
					r.meta.Tracks.FirstHostNs = s.TimeNs
				}
				err = w.Write(&s)
			}
		}
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		r.meta.Tracks.Records = w.Records()
		r.tracksDone <- err
	}()
	return nil
}

// Track hands one tracked frame to the recorder. It never blocks.
func (r *Recorder) Track(s *track.Sample) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.tracks == nil {
		return
	}
	select {
	case r.tracks <- *s:
	default:
		r.droppedTrk++
	}
}

// Audio hands one microphone buffer to the recorder. It never blocks.
func (r *Recorder) Audio(b platform.MicBuffer) {
	r.mu.Lock()
	stopped := r.stopped
	r.mu.Unlock()
	if stopped {
		return
	}
	select {
	case r.audio <- b:
	default:
		r.mu.Lock()
		r.droppedRec++
		r.mu.Unlock()
	}
}

func (r *Recorder) writeAudio(wav *WAVWriter) {
	am := r.meta.Audio
	bufNs := int64(0)
	var nextNs int64
	var err error
	for b := range r.audio {
		if err != nil {
			continue
		}
		if wav.Samples() == 0 {
			am.FirstHostNs = b.HostNs
		} else if b.HostNs != 0 && bufNs > 0 {
			gap := b.HostNs - nextNs
			if gap < 0 {
				gap = -gap
			}
			if gap > bufNs/2 {
				am.Gaps++
				am.GapMaxMs = max(am.GapMaxMs, float64(gap)/1e6)
			}
		}
		bufNs = int64(len(b.Samples)) * 1e9 / platform.MicRate
		nextNs = b.HostNs + bufNs
		err = wav.Write(b.Samples)
	}
	if cerr := wav.Close(); err == nil {
		err = cerr
	}
	am.Samples = wav.Samples()
	r.done <- err
}

func (r *Recorder) stopAudio() error {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return nil
	}
	r.stopped = true
	r.mu.Unlock()
	if r.meta.Audio != nil {
		close(r.audio)
	}
	err := <-r.done
	if r.tracks != nil {
		close(r.tracks)
		if terr := <-r.tracksDone; err == nil {
			err = terr
		}
	}
	return err
}

// Stop finishes every file and writes meta.json.
func (r *Recorder) Stop() (Meta, error) {
	r.meta.StopHostNs = platform.HostNowNs()
	var errs []string
	if r.cam != nil {
		st, err := r.cam.StopRecording()
		name, lock := r.cam.Info()
		r.meta.Video = &VideoMeta{File: "video.mov", Camera: name, Lock: lock,
			FirstHostNs: st.FirstHostNs, Frames: st.Frames, Dropped: st.Dropped}
		if err != nil {
			errs = append(errs, "video: "+err.Error())
		}
	}
	if err := r.stopAudio(); err != nil {
		errs = append(errs, "audio: "+err.Error())
	}
	if tm := r.meta.Tracks; tm != nil {
		r.mu.Lock()
		tm.Dropped = r.droppedTrk
		r.mu.Unlock()
	}
	if am := r.meta.Audio; am != nil {
		am.DroppedShim = r.mic.Dropped()
		r.mu.Lock()
		am.DroppedRecorder = r.droppedRec
		r.mu.Unlock()
	}
	if r.meta.Audio != nil && r.meta.Video != nil && r.meta.Audio.FirstHostNs != 0 && r.meta.Video.FirstHostNs != 0 {
		d := float64(r.meta.Video.FirstHostNs-r.meta.Audio.FirstHostNs) / 1e6
		r.meta.VideoMinusAudioMs = &d
	}
	if err := WriteMeta(filepath.Join(r.Dir, "meta.json"), &r.meta); err != nil {
		errs = append(errs, "meta: "+err.Error())
	}
	if len(errs) > 0 {
		return r.meta, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	log.Printf("session: wrote %s", r.Dir)
	return r.meta, nil
}

// WriteMeta writes m as indented JSON.
func WriteMeta(path string, m *Meta) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// ReadMeta reads a take's meta.json.
func ReadMeta(dir string) (*Meta, error) {
	b, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}
