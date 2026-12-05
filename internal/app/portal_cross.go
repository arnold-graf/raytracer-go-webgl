package app

import (
	"math"

	"raytracer/internal/vec"
)

// crossPortals carries the player through a live portal (plans/portals.md)
// they walked through this frame: if the eye's path from `from` to where it
// is now passes through a portal's opening, the eye, the facing and the
// momentum are moved by that portal's link, so they step out of the other
// end as if it were a doorway. Nothing fades and nothing loads: both ends are
// already in the scene (sceneio.loadPortalCells).
func (g *Game) crossPortals(from vec.V) {
	if g.sc == nil || len(g.sc.Portals) == 0 || g.cam.NoClip {
		return
	}
	i, ok := g.sc.PortalCrossed(from, g.cam.Pos)
	if !ok {
		return
	}
	xf := g.sc.Portals[i].ToLink
	pose := g.cam.Pose()
	pose.Pos = xf.ToWorld(g.cam.Pos)
	// The camera looks along (-sin yaw, -cos yaw) on the ground (the
	// movement axes in joltphys.UpdatePlayer); turn that and read the yaw
	// back. Portals stand upright, so pitch carries over unchanged.
	fwd := xf.RotateDir(vec.New(-math.Sin(pose.Yaw), 0, -math.Cos(pose.Yaw)))
	pose.Yaw = math.Atan2(-fwd.X, -fwd.Z)
	g.cam.SetPose(pose)
	if g.jolt != nil {
		g.jolt.TeleportPlayer(g.cam.Pos, xf.RotateDir)
	}
	g.updateHUDPos()
}
