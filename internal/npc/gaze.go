package npc

import (
	"math"
	"math/rand"

	"raytracer/internal/character"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

const (
	noticeRange = 7.0 // m
	noticeEvery = 0.25
	noticeAngle = 100 * math.Pi / 180 // off the body's heading, either side

	headYawMax, headPitchMax = 1.05, 0.5
	eyeYawMax, eyePitchMax   = 0.5, 0.3
	headShare                = 0.85 // the eyes do the rest of a turn
	headStiffness            = 45.0 // 1/s^2, critically damped
	eyeRate                  = 25.0 // 1/s
	blinkTime                = 0.16 // s, down and up again
)

// gaze is where one NPC looks: at the player when they are near and in view,
// otherwise here and there. The head turns through the animation driver, the
// eyes then aim from wherever the head really is.
type gaze struct {
	rng  *rand.Rand
	face character.Face

	headYawVel, headPitchVel float64
	noticeIn                 float64
	notices                  bool
	glanceIn                 float64
	glanceYaw, glancePitch   float64
	blinkIn                  float64
	target                   vec.V // world point the eyes aim at
}

func newGaze(seed int) *gaze {
	g := &gaze{rng: rand.New(rand.NewSource(int64(seed) + 1))}
	g.blinkIn = 1 + 3*g.rng.Float64()
	g.noticeIn = noticeEvery * g.rng.Float64()
	return g
}

func (g *gaze) turnHead(a *Agent, sc *scene.Scene, watch *vec.V, dt float64) {
	if g == nil || dt <= 0 {
		return
	}
	shown := a.poses
	if a.Ragdoll == nil || len(shown) == 0 {
		shown = a.Driver.World
	}
	eyes := a.Body.Eyes(a.Rig, shown)
	body := a.Driver.Heading() * math.Pi / 180

	if g.noticeIn -= dt; g.noticeIn <= 0 {
		g.noticeIn = noticeEvery
		g.notices = watch != nil && canSee(sc, eyes, *watch, body)
	}
	var yaw, pitch float64
	if g.notices && watch != nil {
		g.target = *watch
		yaw, pitch = character.YawPitch(watch.Sub(eyes))
		yaw = math.Remainder(yaw-body, 2*math.Pi)
	} else {
		if g.glanceIn -= dt; g.glanceIn <= 0 {
			g.glanceIn = 1.5 + 3.5*g.rng.Float64()
			g.glanceYaw, g.glancePitch = 0, 0
			if g.rng.Float64() < 0.6 { // else straight ahead
				g.glanceYaw = (g.rng.Float64()*2 - 1) * 0.8
				g.glancePitch = (g.rng.Float64()*2 - 1) * 0.12
			}
		}
		yaw, pitch = g.glanceYaw, g.glancePitch
		s, c := math.Sincos(yaw + body)
		g.target = eyes.Add(vec.V{X: -s * 5, Y: 5 * math.Tan(pitch), Z: -c * 5})
	}
	d := a.Driver
	follow(&d.HeadYaw, &g.headYawVel, clamp(yaw*headShare, headYawMax), dt)
	follow(&d.HeadPitch, &g.headPitchVel, clamp(pitch*headShare-d.HeadDroop(), headPitchMax), dt)
}

func (g *gaze) aimEyes(a *Agent, shown []vec.Pose, dt float64) {
	if g == nil || dt <= 0 {
		return
	}
	yaw, pitch := a.Body.Aim(a.Rig, shown, g.target)
	k := 1 - math.Exp(-eyeRate*dt)
	g.face.Yaw += (clamp(yaw, eyeYawMax) - g.face.Yaw) * k
	g.face.Pitch += (clamp(pitch, eyePitchMax) - g.face.Pitch) * k

	if g.blinkIn -= dt; g.blinkIn <= -blinkTime {
		g.blinkIn = 2 + 4*g.rng.Float64()
	}
	g.face.Lid = 0
	if g.blinkIn < 0 {
		g.face.Lid = math.Sin(-g.blinkIn / blinkTime * math.Pi)
	}
}

// canSee reports whether a character with its eyes at from, standing with
// heading body (radians), notices the point at.
func canSee(sc *scene.Scene, from, at vec.V, body float64) bool {
	to := at.Sub(from)
	dist := to.Len()
	if dist > noticeRange || dist < 1e-3 {
		return false
	}
	yaw, _ := character.YawPitch(to)
	if math.Abs(math.Remainder(yaw-body, 2*math.Pi)) > noticeAngle {
		return false
	}
	return !sc.CastRayStatic(vec.Ray{Origin: from, Dir: to.Scale(1 / dist)}, dist-0.05).Hit
}

// follow moves x toward target like a critically damped spring.
func follow(x, vel *float64, target, dt float64) {
	*vel += (headStiffness*(target-*x) - 2*math.Sqrt(headStiffness)**vel) * dt
	*x += *vel * dt
}

func clamp(x, limit float64) float64 { return math.Max(-limit, math.Min(limit, x)) }
