package metal

import (
	"math"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// hazyPair is a clear level joined by a portal at the origin, facing +Z, to a
// hazy one 200 along X.
func hazyPair(haze *scene.Fog) *scene.Scene {
	inf := math.Inf(1)
	door := func(x float64, cell, link int, dx float64) scene.PortalFrame {
		return scene.PortalFrame{Center: vec.New(x, 0, 0), Right: vec.New(1, 0, 0), Up: vec.New(0, 1, 0),
			Normal: vec.New(0, 0, 1), Width: 2, Height: 3, Cell: cell, Link: link, ToLink: scene.Translation(vec.New(dx, 0, 0))}
	}
	return &scene.Scene{
		Cells: []scene.Cell{
			{Min: vec.New(-inf, -inf, -inf), Max: vec.New(100, inf, inf)},
			{Min: vec.New(100, -inf, -inf), Max: vec.New(inf, inf, inf), Fog: haze},
		},
		Portals: []scene.PortalFrame{door(0, 0, 1, 200), door(200, 1, 0, -200)},
	}
}

func lookFrom(x, z, fz float64) fogEye {
	return fogEye{pos: vec.New(x, 0, z), fwd: vec.New(0, 0, fz), right: vec.New(1, 0, 0), up: vec.New(0, 1, 0)}
}

func fogShows(sc *scene.Scene, eye fogEye) bool {
	gates, inside := fogSeen(sc, fogMedia(sc), eye, 50)
	return inside || len(gates) > 0
}

func TestFogMediaPerLevel(t *testing.T) {
	haze := &scene.Fog{Density: 0.02}
	if m := fogMedia(hazyPair(haze)); m[0] != nil || m[1] != haze {
		t.Fatalf("media %v", m)
	}
	if m := fogMedia(&scene.Scene{Fog: haze}); len(m) != 1 || m[0] != haze {
		t.Fatalf("a level without portals: %v", m)
	}
}

// Haze behind a portal shows from outside, and costs nothing when it cannot.
func TestFogInViewThroughAPortal(t *testing.T) {
	sc := hazyPair(&scene.Fog{Density: 0.02})
	for _, c := range []struct {
		name string
		eye  fogEye
		want bool
	}{
		{"facing the portal", lookFrom(0, 10, -1), true},
		{"back to the portal", lookFrom(0, 10, 1), false},
		{"inside", lookFrom(200, -5, -1), true},
	} {
		if got := fogShows(sc, c.eye); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	clear := hazyPair(nil)
	if fogShows(clear, lookFrom(0, 10, -1)) {
		t.Error("clear levels show haze")
	}
}

// Stepping through a portal is one step for the haze's history, not a jump of
// 200 m.
func TestFogPrevEyeCrossesPortals(t *testing.T) {
	sc := hazyPair(&scene.Fog{Density: 0.02})
	before, after := lookFrom(0, 0.02, -1), lookFrom(200, -0.02, -1)
	if d := fogPrevEye(sc, before, after).pos.Sub(after.pos).Len(); d > 0.1 {
		t.Fatalf("history is %.2f m off after a crossing", d)
	}
	near := lookFrom(0, 0.06, -1)
	if got := fogPrevEye(sc, near, before); got != near {
		t.Fatalf("a plain step moved the old camera to %v", got.pos)
	}
}

// A smoky room shows from the street in front of it, from beyond a portal, and
// not from behind or far away.
func TestFogBoxInView(t *testing.T) {
	sc := hazyPair(nil)
	sc.FogBoxes = []scene.FogBox{{Fog: scene.Fog{Density: 0.05}, Center: vec.New(200, 0, -10),
		HX: vec.New(2, 0, 0), HY: vec.New(0, 2, 0), HZ: vec.New(0, 0, 2)}}
	for _, c := range []struct {
		name string
		eye  fogEye
		want bool
	}{
		{"in front", lookFrom(200, 0, -1), true},
		{"back to it", lookFrom(200, 0, 1), false},
		{"far off", lookFrom(200, 90, -1), false},
		{"through the portal", lookFrom(0, 5, -1), true},
		{"portal behind", lookFrom(0, 5, 1), false},
	} {
		if got := fogShows(sc, c.eye); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// The packed box takes its corners to +-1 however it is turned and stretched.
func TestPackFogBox(t *testing.T) {
	b := scene.FogBox{Center: vec.New(10, 2, -3), HX: vec.New(3, 0, 4), HY: vec.New(0, 2, 0), HZ: vec.New(-0.8, 0, 0.6)}
	m := packFogBox(b)
	p := b.Center.Add(b.HX).Sub(b.HY).Add(b.HZ)
	for i, want := range [3]float64{1, -1, 1} {
		got := float64(m[4*i])*p.X + float64(m[4*i+1])*p.Y + float64(m[4*i+2])*p.Z + float64(m[4*i+3])
		if math.Abs(got-want) > 1e-5 {
			t.Errorf("axis %d: %v, want %v", i, got, want)
		}
	}
}
