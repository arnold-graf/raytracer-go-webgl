package clay

import "math"

// DummyHoldFPS is the held-frame rate of Dummy, the plan's default
// clay.hold_fps.
const DummyHoldFPS = 12

// Dummy is M0's stand-in for tracking: a pose that animates with time t
// (seconds), held on twos at DummyHoldFPS like the real clay layer will be.
// The jaw opens and closes, the cheeks puff out of phase with it, and the head
// sways and nods, so every part of the placeholder visibly moves.
func Dummy(t float64) Frame {
	held := uint32(math.Floor(t * DummyHoldFPS))
	ht := float64(held) / DummyHoldFPS
	f := NeutralFrame()
	f.HeldFrameIndex = held
	f.BoilSeed = held
	f.Weights[JawOpen] = float32(0.5 - 0.5*math.Cos(2*math.Pi*0.4*ht))
	f.Weights[CheekPuff] = float32(0.5 - 0.5*math.Cos(2*math.Pi*0.25*ht+math.Pi))
	yaw := 0.35 * math.Sin(2*math.Pi*0.15*ht)
	pitch := 0.12 * math.Sin(2*math.Pi*0.23*ht)
	f.Head = HeadRotation(yaw, pitch, 0, [3]float64{})
	return f
}
