package scene

import "raytracer/internal/vec"

// FogBoxMax is how many haze boxes a scene may hold (msl/scene.h's FOG_BOX_MAX).
const FogBoxMax = 8

// FogBox is haze in one box of the world, a smoky room in a level whose air is
// otherwise clear (scene [[fog_box]]). Inside it replaces the level's own [fog].
// Its Fog dims the view only: AttenuateLights does not apply.
type FogBox struct {
	Fog
	// Center and the three half edges, at right angles to each other.
	Center     vec.V
	HX, HY, HZ vec.V
}

// Placed is the box moved by an include's transform.
func (b FogBox) Placed(xf *Transform) FogBox {
	if xf == nil {
		return b
	}
	c := xf.ToWorld(b.Center)
	edge := func(h vec.V) vec.V { return xf.ToWorld(b.Center.Add(h)).Sub(c) }
	b.Center, b.HX, b.HY, b.HZ = c, edge(b.HX), edge(b.HY), edge(b.HZ)
	return b
}

// Radius is that of the sphere around the box.
func (b FogBox) Radius() float64 { return b.HX.Add(b.HY).Add(b.HZ).Len() }
