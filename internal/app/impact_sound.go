package app

import (
	"math"
	"math/rand"
	"sort"

	"raytracer/internal/joltphys"
)

// Impact sound tuning. A hit at impactLoudSpeed (m/s of velocity change) or
// more plays at full strength; impactRefDist is the distance at which a hit
// is half as loud; impactGain sets the level against footsteps; at most
// impactVoicesPerTick sound at once, so a toppling stack is a clatter rather
// than a wall of noise.
const (
	impactLoudSpeed     = 6.0
	impactRefDist       = 3.0
	impactGain          = 0.35
	impactVoicesPerTick = 4
)

// playImpacts sounds the props that hit something during this tick's physics
// step: a chonk, or a clink for glass.
func (g *Game) playImpacts() {
	hits := g.jolt.TakeImpacts()
	if g.snd == nil || len(hits) == 0 {
		return
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Speed > hits[j].Speed })
	if len(hits) > impactVoicesPerTick {
		hits = hits[:impactVoicesPerTick]
	}
	_, right, _ := g.cam.Basis()
	for _, h := range hits {
		hard, gain, pitch := impactVoice(h)
		d := h.Pos.Sub(g.cam.Pos).Len() / impactRefDist
		gain *= impactGain / (1 + d*d)
		pitch *= 1 + (rand.Float64()-0.5)*0.12
		g.snd.Impact(h.Glass, hard, gain, pitch, h.Pos, g.cam.Pos, right)
	}
}

// impactVoice maps an impact to how hard it sounds, how loud it plays, and its
// pitch. Heavy props chonk louder and lower; glass rings at its own pitch, as
// loud for a light bottle as for a heavy one.
func impactVoice(h joltphys.Impact) (hard, gain, pitch float64) {
	hard = math.Min(1, h.Speed/impactLoudSpeed)
	if h.Glass {
		return hard, 0.25 + 0.75*hard, 1
	}
	mass := math.Max(h.Mass, 0.05)
	weight := math.Min(1.2, math.Max(0.35, 0.7*math.Pow(mass, 0.25)))
	pitch = math.Min(1.5, math.Max(0.65, math.Pow(mass, -0.12)))
	return hard, (0.25 + 0.75*hard) * weight, pitch
}
