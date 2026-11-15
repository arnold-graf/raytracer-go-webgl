package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

	"raytracer/internal/platform"
	"raytracer/internal/session"
	"raytracer/internal/track"
)

// runDump is `claytool dump <session>`: tracks.bin as JSON lines, one per
// tracker frame. Weights are arrays in channel order (see internal/clay).
func runDump(dir string) error {
	samples, err := session.ReadTracks(filepath.Join(dir, "tracks.bin"))
	if err != nil {
		return err
	}
	w := bufio.NewWriter(os.Stdout)
	defer w.Flush()
	enc := json.NewEncoder(w)
	type line struct {
		TimeNs     int64        `json:"t_ns"`
		Found      bool         `json:"found"`
		Presence   float32      `json:"presence"`
		Raw        []float32    `json:"raw,omitempty"`
		Calibrated []float32    `json:"calibrated,omitempty"`
		Pose       *[16]float32 `json:"pose,omitempty"`
		Head       *[16]float32 `json:"head,omitempty"`
	}
	for i := range samples {
		s := &samples[i]
		l := line{TimeNs: s.TimeNs, Found: s.Found, Presence: s.Presence}
		if s.Found {
			l.Raw, l.Calibrated, l.Pose, l.Head = s.Raw[:], s.Calibrated[:], &s.Pose, &s.Head
		}
		if err := enc.Encode(l); err != nil {
			return err
		}
	}
	return nil
}

// runOfflineTracks is `claytool tracks <session>`: tracks a take's video.mov
// (recorded with -record-video) into tracks.bin, with the saved calibration,
// on the take's host clock. It refuses to overwrite an existing tracks.bin.
func runOfflineTracks(dir string, prov track.Provider, fovY float64) error {
	out := filepath.Join(dir, "tracks.bin")
	if _, err := os.Stat(out); err == nil {
		return fmt.Errorf("%s exists; move it away first", out)
	}
	meta, err := session.ReadMeta(dir)
	if err != nil {
		return err
	}
	if meta.Video == nil {
		return errors.New("the take has no video.mov (record with -record-video)")
	}
	var cal *track.Calibration
	if p, err := track.CalibrationPath(); err == nil {
		if c, err := track.LoadCalibration(p); err == nil {
			cal = c
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if cal == nil {
		log.Printf("tracks: no saved calibration, using the identity")
	}
	tr, err := track.NewTracker(prov)
	if err != nil {
		return err
	}
	defer tr.Close()
	tr.SetFovY(fovY)
	pipe := track.NewPipeline(cal)
	mv, err := platform.OpenMovie(filepath.Join(dir, meta.Video.File))
	if err != nil {
		return err
	}
	defer mv.Close()
	w, err := session.CreateTracks(out)
	if err != nil {
		return err
	}
	var res track.Result
	var smp track.Sample
	var pts0 int64
	found := 0
	for i := 0; ; i++ {
		f, ok, err := mv.Next()
		if err != nil {
			w.Close()
			return err
		}
		if !ok {
			break
		}
		if i == 0 {
			pts0 = f.HostNs
		}
		if err := tr.Process(f.Pix, f.W, f.H, &res); err != nil {
			w.Close()
			return err
		}
		pipe.Step(&res, meta.Video.FirstHostNs+(f.HostNs-pts0), &smp)
		if smp.Found {
			found++
		}
		if err := w.Write(&smp); err != nil {
			w.Close()
			return err
		}
		if (i+1)%300 == 0 {
			log.Printf("tracks: %d frames", i+1)
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	meta.Tracks = &session.TracksMeta{File: "tracks.bin", Version: session.TracksVersion, Records: w.Records(),
		Calibration: pipe.Cal, Models: track.ModelHashes()}
	if w.Records() > 0 {
		meta.Tracks.FirstHostNs = meta.Video.FirstHostNs
	}
	if err := session.WriteMeta(filepath.Join(dir, "meta.json"), meta); err != nil {
		return err
	}
	fmt.Printf("%s: %d frames, face in %d\n", out, w.Records(), found)
	return nil
}
