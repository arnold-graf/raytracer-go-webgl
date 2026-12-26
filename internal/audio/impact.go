package audio

import (
	"math"
	"math/rand"

	"raytracer/internal/vec"
)

// Impact plays the sound of a thrown or knocked prop hitting something at pos:
// a woody "chonk" for most props, a ringing clink for glass. hard (0..1) is how
// violent the hit was and brightens the sound; gain and pitch are applied at
// playback like a footstep's.
func (e *Engine) Impact(glass bool, hard, gain, pitch float64, pos, listenerPos, listenerRight vec.V) {
	if e == nil {
		return
	}
	var buf []float32
	if glass {
		buf = SynthesizeGlassClink(sampleRate, hard, e.rng)
	} else {
		buf = SynthesizeChonk(sampleRate, hard, e.rng)
	}
	gainL, gainR := panGains(pos, listenerPos, listenerRight, gain)
	e.mixer.AddPan(buf, gainL, gainR, pitch)
}

// SynthesizeChonk builds a solid prop landing on something: a low thump that
// drops in pitch as the energy leaves, a short hollow knock in the low mids,
// and, for harder hits, a little more of the knock's bite.
func SynthesizeChonk(sr int, hard float64, rng *rand.Rand) []float32 {
	fs := float64(sr)
	n := int(0.3 * fs)
	sig := make([]float64, n)

	// Thump: a sine sweeping down from ~150 Hz, the "ch" of the chonk.
	f0 := 130 + rng.Float64()*40
	phase := 0.0
	for i := range sig {
		t := float64(i) / fs
		f := f0 * (0.5 + 0.5*math.Exp(-t/0.03))
		phase += 2 * math.Pi * f / fs
		sig[i] = math.Sin(phase) * math.Exp(-t/0.055)
	}

	// Knock: the prop's own body ringing briefly, the "onk".
	knock := noiseBurst(n, 0.05, rng)
	runChain(knock,
		peaking(230+rng.Float64()*60, 4, 12, fs),
		peaking(520+rng.Float64()*120, 5, 8, fs),
		highpass(70, 0.6, fs),
		lowpass(1200+1800*hard, 0.6, fs))
	normalize(knock, 1)
	for i := range sig {
		sig[i] = sig[i]*0.8 + knock[i]*(0.55+0.3*hard)
	}

	softenAttack(sig, int(0.002*fs))
	normalize(sig, 0.6)
	applyFadeOut(sig, int(0.04*fs))
	return toF32(sig)
}

// glassModes are the frequency ratios of a glass cylinder's first ring modes
// (n = 2, 3, 4 lobes round the wall), which are what make a bottle clink
// rather than ring like a bell.
var glassModes = [...]struct{ ratio, amp, tau float64 }{
	{1, 1, 0.13},
	{2.83, 0.45, 0.065},
	{5.42, 0.2, 0.035},
}

// SynthesizeGlassClink builds a bottle hitting something: a bright click, the
// wall's inharmonic ring modes (each split into two slightly detuned partials,
// which gives glass its shimmer), and a short hollow tonk of the air inside.
func SynthesizeGlassClink(sr int, hard float64, rng *rand.Rand) []float32 {
	fs := float64(sr)
	n := int(0.4 * fs)
	sig := make([]float64, n)

	f0 := 1000 + rng.Float64()*450
	for k, m := range glassModes {
		f := f0 * m.ratio * (1 + (rng.Float64()-0.5)*0.03)
		if f > fs*0.45 {
			continue
		}
		// Harder hits excite the upper modes more.
		amp := m.amp * (1 - 0.5*float64(k)*(1-hard))
		split := 1 + 0.002 + rng.Float64()*0.004
		p1, p2 := rng.Float64()*2*math.Pi, rng.Float64()*2*math.Pi
		for i := range sig {
			t := float64(i) / fs
			s := math.Sin(2*math.Pi*f*t+p1) + 0.7*math.Sin(2*math.Pi*f*split*t+p2)
			sig[i] += amp * s * math.Exp(-t/m.tau)
		}
	}

	// The air in the bottle: a low, quickly damped tonk.
	fb := 320 + rng.Float64()*120
	for i := range sig {
		t := float64(i) / fs
		sig[i] += 0.6 * math.Sin(2*math.Pi*fb*t) * math.Exp(-t/0.025)
	}

	// Contact click.
	click := noiseBurst(int(0.006*fs), 0.2, rng)
	runChain(click, highpass(2500, 0.6, fs))
	for i := range click {
		sig[i] += click[i] * (0.4 + 0.6*hard)
	}

	softenAttack(sig, int(0.0005*fs))
	normalize(sig, 0.5)
	applyFadeOut(sig, int(0.08*fs))
	return toF32(sig)
}
