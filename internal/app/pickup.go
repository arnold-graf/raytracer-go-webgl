package app

import (
	"fmt"
	"math"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"

	"raytracer/internal/camera"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Where a carried object sits, in the screen coordinates camera.Ray takes
// (u right, v up, both -1..1 across the view), and how far in front of the eye
// its nearest point stays.
const (
	heldScreenU   = 0.55
	heldScreenV   = -0.5
	heldClearance = 0.35
)

// throwSpeed is the release speed in metres per second (rigid bodies run on
// real time); throwLift tilts the throw up from the line of sight.
const (
	throwSpeed = 7.0
	throwLift  = 0.5
)

// Holding the throw button charges the throw: over throwChargeSeconds the
// object is drawn back towards the eye by up to throwPull metres, and the
// release speed rises to throwMaxBoost times throwSpeed.
const (
	throwChargeSeconds = 2.0
	throwPull          = 0.2
	throwMaxBoost      = 2.0
)

// heldItem is the pickup being carried. rot is the body's orientation when it
// was picked up with the camera's yaw taken out, so it turns with the player
// but stays upright. from is where it lay, and lift how far (0..1) it has
// traveled from there into the hand. charging is set while the throw button
// is held, and charge counts the seconds it has been (capped).
type heldItem struct {
	body     scene.DynamicBody
	rot      *scene.Transform
	radius   float64
	pose     *scene.Transform
	from     *scene.Transform
	lift     float64
	charging bool
	charge   float64
}

// chargeFrac is how far the throw is charged, 0..1.
func (h *heldItem) chargeFrac() float64 {
	return h.charge / throwChargeSeconds
}

// pickupSeconds is how long a picked-up object takes to reach the hand.
const pickupSeconds = 0.2

func handlePickup(ctx *UseContext) error {
	g := ctx.Game
	if g.jolt == nil || g.held != nil {
		return nil
	}
	body := ctx.Interact.Pickup
	pose, ok := g.jolt.Hold(body)
	if !ok {
		return fmt.Errorf("pickup %q: no physics body", ctx.Interact.Hint)
	}
	unyaw := scene.NewRigidTransform(0, -g.cam.Yaw*180/math.Pi, 0, vec.V{})
	g.held = &heldItem{
		body:   body,
		rot:    unyaw.Compose(scene.Translation(pose.Translation().Neg()).Compose(pose)),
		radius: g.jolt.HeldRadius(g.sc, body, pose),
		pose:   pose,
		from:   pose,
	}
	return nil
}

// heldPose is where the carried object's body frame goes for the current
// camera: towards the bottom right of the view, far enough out that none of
// it reaches the eye, and drawn back as the throw charges. It is pulled in
// towards the eye where it would overlap the floor, a wall or another body.
func (g *Game) heldPose() *scene.Transform {
	fwd, right, up := g.cam.Basis()
	aspect := float64(g.rw) / float64(g.rh)
	dir := g.cam.Ray(fwd, right, up, heldScreenU, heldScreenV, aspect, camera.FOVScale).Dir
	dist := (heldClearance + g.held.radius) / dir.Dot(fwd)
	pos := g.cam.Pos.Add(dir.Scale(dist)).Sub(fwd.Scale(throwPull * g.held.chargeFrac()))
	pos = g.jolt.ClearPath(g.cam.Pos, pos, g.held.radius)
	yaw := scene.NewRigidTransform(0, g.cam.Yaw*180/math.Pi, 0, pos)
	return yaw.Compose(g.held.rot)
}

// placeHeld moves the carried object with the camera; once per tick, after
// the player has moved. Just after pickup it eases from where it lay towards
// the hand, chasing the hand if the player moves meanwhile.
func (g *Game) placeHeld() {
	if g.held == nil || g.jolt == nil {
		return
	}
	h := g.held
	h.pose = g.heldPose()
	if h.lift < 1 {
		h.lift = math.Min(1, h.lift+1.0/(60*pickupSeconds))
		h.pose = scene.LerpTransform(h.from, h.pose, scene.SmoothStep(h.lift))
	}
	g.jolt.PlaceHeld(g.sc, g.held.body, g.held.pose)
}

// handleThrow charges and throws the carried object along the line of sight
// with the primary action: left mouse button while the mouse is captured, or
// the right shoulder button. Pressing starts the charge, releasing throws.
func (g *Game) handleThrow(clicked bool) {
	if g.held == nil || g.jolt == nil {
		return
	}
	h := g.held
	if !h.charging {
		if clicked || g.throwButtonJustPressed() {
			h.charging, h.charge = true, 0
		}
		return
	}
	if g.throwButtonHeld() {
		h.charge = math.Min(throwChargeSeconds, h.charge+1.0/60)
		return
	}
	fwd, _, _ := g.cam.Basis()
	start := h.pose.Translation()
	// Aim where the crosshair points rather than parallel to it, so the
	// object, starting off to the side, crosses the centre of the view.
	target := g.cam.Pos.Add(fwd.Scale(8))
	dir := target.Sub(start).Normalize().Add(vec.V{Y: throwLift}).Normalize()
	speed := throwSpeed * (1 + (throwMaxBoost-1)*h.chargeFrac())
	g.jolt.Release(g.sc, h.body, h.pose, dir.Scale(speed))
	g.held = nil
}

func (g *Game) throwButtonJustPressed() bool {
	id, ok := g.activeGamepad()
	if !ok {
		return false
	}
	return inpututil.IsStandardGamepadButtonJustPressed(id, ebiten.StandardGamepadButtonFrontTopRight)
}

func (g *Game) throwButtonHeld() bool {
	if g.locked && ebiten.IsMouseButtonPressed(ebiten.MouseButtonLeft) {
		return true
	}
	id, ok := g.activeGamepad()
	return ok && ebiten.IsStandardGamepadButtonPressed(id, ebiten.StandardGamepadButtonFrontTopRight)
}
