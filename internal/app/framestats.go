package app

import (
	"log"
	"os"
	"time"

	"raytracer/internal/render"
)

// frameStats is an opt-in (RAYTRACER_FRAME_LOG=1) breakdown of where the wall
// time between traced frames goes, logged once a second. The HUD's fps is the
// traced rate and its "max" is 1000 / GPU ms, so when the two disagree the
// difference is spent somewhere the GPU timer cannot see: Update (physics,
// NPCs), waiting in Render for the previous frame, packing, the upload to
// Ebiten, or a Draw that waits for the next display refresh. These are the
// numbers that tell those apart.
type frameStats struct {
	on      bool
	windowT time.Time

	lastDraw, lastTrace time.Time

	draws, traces, updates int
	drawGap, traceGap      span // between successive Draws / traced Draws
	drawDur, updateDur     span // inside Draw / Update
	renderDur, uploadDur   span // inside Render / WritePixels, traced Draws only
	gpu                    span
	// Render's CPU phases (render.PhaseTimings), traced Draws only.
	wait, read, pack, write, accel, submit span
}

// span accumulates a mean and a max, in milliseconds.
type span struct{ sum, max float64 }

func (s *span) add(d time.Duration) {
	ms := float64(d.Microseconds()) / 1000
	s.sum += ms
	s.max = max(s.max, ms)
}

func (s span) mean(n int) float64 {
	if n == 0 {
		return 0
	}
	return s.sum / float64(n)
}

func newFrameStats() frameStats {
	return frameStats{on: os.Getenv("RAYTRACER_FRAME_LOG") == "1"}
}

func (f *frameStats) update(d time.Duration) {
	if !f.on {
		return
	}
	f.updates++
	f.updateDur.add(d)
}

// draw records one Draw. traced is whether it ray-traced a frame; render and
// upload are the time spent in Render and WritePixels when it did, and ph the
// renderer's phase timings for that call.
func (f *frameStats) draw(start time.Time, total time.Duration, traced bool, renderDur, upload time.Duration, ph render.PhaseTimings) {
	if !f.on {
		return
	}
	if !f.lastDraw.IsZero() {
		f.drawGap.add(start.Sub(f.lastDraw))
	}
	f.lastDraw = start
	f.draws++
	f.drawDur.add(total)
	if traced {
		if !f.lastTrace.IsZero() {
			f.traceGap.add(start.Sub(f.lastTrace))
		}
		f.lastTrace = start
		f.traces++
		f.renderDur.add(renderDur)
		f.uploadDur.add(upload)
		msd := func(ms float64) time.Duration { return time.Duration(ms * float64(time.Millisecond)) }
		f.gpu.add(msd(ph.GPU))
		f.wait.add(msd(ph.Wait))
		f.read.add(msd(ph.Readback))
		f.pack.add(msd(ph.Pack))
		f.write.add(msd(ph.Upload))
		f.accel.add(msd(ph.Accel))
		f.submit.add(msd(ph.Submit))
	}
	if f.windowT.IsZero() {
		f.windowT = start
		return
	}
	if start.Sub(f.windowT) < time.Second {
		return
	}
	log.Printf("frames: %d traced/s of %d draws, %d updates | trace gap %.1f (max %.1f) | draw gap %.1f (max %.1f) | gpu %.1f | render %.1f (max %.1f) upload %.1f | draw %.1f (max %.1f) update %.1f (max %.1f) ms",
		f.traces, f.draws, f.updates,
		f.traceGap.mean(f.traces-1), f.traceGap.max,
		f.drawGap.mean(f.draws-1), f.drawGap.max,
		f.gpu.mean(f.traces),
		f.renderDur.mean(f.traces), f.renderDur.max, f.uploadDur.mean(f.traces),
		f.drawDur.mean(f.draws), f.drawDur.max,
		f.updateDur.mean(f.updates), f.updateDur.max)
	log.Printf("render:  wait %.1f (max %.1f) | readback %.1f | pack %.1f (max %.1f) | write %.1f | accel %.1f (max %.1f) | submit %.1f (max %.1f) ms",
		f.wait.mean(f.traces), f.wait.max, f.read.mean(f.traces),
		f.pack.mean(f.traces), f.pack.max, f.write.mean(f.traces),
		f.accel.mean(f.traces), f.accel.max, f.submit.mean(f.traces), f.submit.max)
	*f = frameStats{on: true, windowT: start, lastDraw: f.lastDraw, lastTrace: f.lastTrace}
}
