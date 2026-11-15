package clay

import "math"

// SweepSeconds is how long Sweep spends on each channel.
const SweepSeconds = 1.6

// Sweep animates every channel except _neutral in turn, 0 -> 1 -> 0 over
// SweepSeconds each, for checking the face's mapping (clayface -sweep). It
// returns the frame and the channel being swept.
func Sweep(t float64) (Frame, Channel) {
	n := float64(NumChannels - 1)
	k := math.Mod(math.Max(t, 0)/SweepSeconds, n)
	ch := Channel(1 + int(k))
	ph := k - math.Floor(k) // 0..1 within the channel
	// Up over the first 40%, held for 20%, down over the last 40%.
	var w float64
	switch {
	case ph < 0.4:
		w = ph / 0.4
	case ph < 0.6:
		w = 1
	default:
		w = (1 - ph) / 0.4
	}
	f := NeutralFrame()
	f.Weights[ch] = float32(0.5 - 0.5*math.Cos(math.Pi*w))
	return f, ch
}
