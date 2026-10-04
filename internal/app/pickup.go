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

// heldItem is the pickup being carried. rot is the body's orientation when it
// was picked up with the camera's yaw taken out, so it turns with the player
// but stays upright.
type heldItem struct {
	body   scene.DynamicBody
	rot    *scene.Transform
	radius float64
	pose   *scene.Transform
}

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
	}
	g.placeHeld()
	return nil
}

// heldPose is where the carried object's body frame goes for the current
// camera: towards the bottom right of the view, far enough out that none of
// it reaches the eye.
func (g *Game) heldPose() *scene.Transform {
	fwd, right, up := g.cam.Basis()
	aspect := float64(g.rw) / float64(g.rh)
	dir := g.cam.Ray(fwd, right, up, heldScreenU, heldScreenV, aspect, camera.FOVScale).Dir
	dist := (heldClearance + g.held.radius) / dir.Dot(fwd)
	yaw := scene.NewRigidTransform(0, g.cam.Yaw*180/math.Pi, 0, g.cam.Pos.Add(dir.Scale(dist)))
	return yaw.Compose(g.held.rot)
}

// placeHeld moves the carried object with the camera; once per tick, after
// the player has moved.
func (g *Game) placeHeld() {
	if g.held == nil || g.jolt == nil {
		return
	}
	g.held.pose = g.heldPose()
	g.jolt.PlaceHeld(g.sc, g.held.body, g.held.pose)
}

// handleThrow throws the carried object along the line of sight on the
// primary action: left click while the mouse is captured, or the right
// shoulder button.
func (g *Game) handleThrow(clicked bool) {
	if g.held == nil || g.jolt == nil {
		return
	}
	if !clicked && !g.throwButtonJustPressed() {
		return
	}
	fwd, _, _ := g.cam.Basis()
	start := g.held.pose.Translation()
	// Aim where the crosshair points rather than parallel to it, so the
	// object, starting off to the side, crosses the centre of the view.
	target := g.cam.Pos.Add(fwd.Scale(8))
	dir := target.Sub(start).Normalize().Add(vec.V{Y: throwLift}).Normalize()
	g.jolt.Release(g.sc, g.held.body, g.held.pose, dir.Scale(throwSpeed))
	g.held = nil
}

func (g *Game) throwButtonJustPressed() bool {
	id, ok := g.activeGamepad()
	if !ok {
		return false
	}
	return inpututil.IsStandardGamepadButtonJustPressed(id, ebiten.StandardGamepadButtonFrontTopRight)
}
