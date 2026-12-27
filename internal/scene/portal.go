package scene

import (
	"math"

	"raytracer/internal/vec"
)

// Live portals (plans/portals.md, phases 1-3): an opening in one place that
// shows, and leads to, another. A ray reaching a portal's opening continues
// from the linked portal's opening, carried by the rigid transform between
// the two frames; a player walking through is moved the same way.
//
// A portal's opening is an ordinary thin box in Boxes (BoxIndex) whose
// Surface.Portal is its slot + 1; the renderer reads that to know a hit is a
// portal. The box is emissive in the portal's fallback colour, which is what
// shows once a ray has been through PortalMaxDepth portals.

// PortalMaxDepth is how many portals one ray passes through before the next
// portal it meets is shaded as its fallback colour (plans/portals.md: 3).
const PortalMaxDepth = 3

// PortalMaxCount caps the portals one scene can hold, the size of the
// renderer's portal table.
const PortalMaxCount = 8

// CellMaxCount caps the cells one scene can hold (the root and the files its
// portals load), the size of the renderer's cell table.
const CellMaxCount = 4

// PortalFrame is one portal's opening in world space: a rectangle centred on
// Center, spanning Width along Right and Height along Up, facing Normal (the
// side a player walks in from to go through it "forwards"; both sides work).
type PortalFrame struct {
	ID       string
	Center   vec.V
	Right    vec.V
	Up       vec.V
	Normal   vec.V
	Width    float64
	Height   float64
	BoxIndex int
	// Cell is the index in Scene.Cells of the cell the portal stands in.
	Cell int
	// LinkFile is the cell file the other end is in (absolute path; empty for
	// this portal's own cell) and LinkID that portal's id.
	LinkFile string
	LinkID   string
	// Link is the index in Scene.Portals of the other end, resolved at load.
	Link int
	// ToLink carries a point or direction through this portal to the other
	// end's side; resolved at load.
	ToLink *Transform
}

// Placed maps the frame through an include transform.
func (p PortalFrame) Placed(xf *Transform) PortalFrame {
	if xf == nil {
		return p
	}
	p.Center = xf.ToWorld(p.Center)
	p.Right = xf.RotateDir(p.Right).Normalize()
	p.Up = xf.RotateDir(p.Up).Normalize()
	p.Normal = xf.RotateDir(p.Normal).Normalize()
	return p
}

// frameTransform maps the frame's local space (x along Right, y along Up, z
// along Normal, origin at Center) to world space.
func (p PortalFrame) frameTransform() *Transform {
	return basisTransform(p.Right, p.Up, p.Normal, p.Center)
}

// basisTransform maps local x, y, z onto the world axes x, y, z (the columns
// of the rotation), then moves the origin to pos.
func basisTransform(x, y, z, pos vec.V) *Transform {
	return RigidFromBasis(pos, mat3{
		x.X, y.X, z.X,
		x.Y, y.Y, z.Y,
		x.Z, y.Z, z.Z,
	})
}

// LinkTransform is the rigid transform that carries what enters portal a to
// portal b: a point on a's opening lands on the matching point of b's
// opening, and a ray going into a's front comes out of b's front. Turning by
// half a revolution about Up in between is what makes "into a" become "out
// of b": a's local +x (right) becomes b's -x, as when stepping through a door
// and turning round to look back at it.
func LinkTransform(a, b PortalFrame) *Transform {
	turn := basisTransform(vec.New(-1, 0, 0), vec.New(0, 1, 0), vec.New(0, 0, -1), vec.V{})
	return b.frameTransform().Compose(turn).Compose(a.frameTransform().Inverse())
}

// Crossing reports whether the segment from -> to passes through the
// portal's opening (either side), and the fraction along it where it does.
func (p PortalFrame) Crossing(from, to vec.V) (float64, bool) {
	d0 := from.Sub(p.Center).Dot(p.Normal)
	d1 := to.Sub(p.Center).Dot(p.Normal)
	if (d0 > 0) == (d1 > 0) || d0 == d1 {
		return 0, false
	}
	f := d0 / (d0 - d1)
	hit := from.Add(to.Sub(from).Scale(f)).Sub(p.Center)
	if math.Abs(hit.Dot(p.Right)) > p.Width/2 || math.Abs(hit.Dot(p.Up)) > p.Height/2 {
		return 0, false
	}
	return f, true
}

// PortalCrossed returns the first portal the segment from -> to passes
// through, if any.
func (s *Scene) PortalCrossed(from, to vec.V) (int, bool) {
	if s == nil {
		return -1, false
	}
	best, bestF := -1, 2.0
	for i := range s.Portals {
		if s.Portals[i].ToLink == nil {
			continue
		}
		if f, ok := s.Portals[i].Crossing(from, to); ok && f < bestF {
			best, bestF = i, f
		}
	}
	return best, best >= 0
}

// Cell is one loaded level in a scene that portals join: the root file
// (cell 0) or a file a portal links to, merged at Offset so the cells never
// overlap. Each keeps its own sky and ambient light.
type Cell struct {
	Path     string // absolute path of the cell's scene file
	Offset   vec.V  // where the cell's origin sits in the merged scene
	Min, Max vec.V  // the cell's bounds, for telling which cell a point is in
	Env      Environment
	Fog      *Fog // the level's own [fog]; nil: clear air
}

// CellAt returns the index of the cell whose bounds contain p, or 0 (the
// root) when none does.
func (s *Scene) CellAt(p vec.V) int {
	if s == nil {
		return 0
	}
	for i := range s.Cells {
		c := &s.Cells[i]
		if p.X >= c.Min.X && p.X <= c.Max.X && p.Y >= c.Min.Y && p.Y <= c.Max.Y && p.Z >= c.Min.Z && p.Z <= c.Max.Z {
			return i
		}
	}
	return 0
}
