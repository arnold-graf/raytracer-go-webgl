package metal

import (
	"math"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Each level joined by a portal keeps its own air.
func TestFogFollowsTheCameraLevel(t *testing.T) {
	haze := &scene.Fog{Density: 0.02}
	sc := &scene.Scene{Cells: []scene.Cell{
		{Min: vec.New(math.Inf(-1), math.Inf(-1), math.Inf(-1)), Max: vec.New(100, math.Inf(1), math.Inf(1))},
		{Min: vec.New(100, math.Inf(-1), math.Inf(-1)), Max: vec.New(math.Inf(1), math.Inf(1), math.Inf(1)), Fog: haze},
	}}
	if f := fogAt(sc, vec.New(0, 0, 0)); f != nil {
		t.Fatalf("clear level has fog %v", f)
	}
	if f := fogAt(sc, vec.New(200, 0, 0)); f != haze {
		t.Fatalf("hazy level has fog %v", f)
	}
	if f := fogAt(&scene.Scene{Fog: haze}, vec.V{}); f != haze {
		t.Fatalf("a level without portals has fog %v", f)
	}
}

func TestFogFadesOverACrossing(t *testing.T) {
	a, b := &scene.Fog{Density: 0.02}, &scene.Fog{Density: 0.05}
	var air fogAir
	air.step(nil, true)
	air.step(a, false)
	if air.amount > 0.1 {
		t.Fatalf("haze jumped to %.2f of its density in one frame", air.amount)
	}
	for i := 0; i < fogFadeFrames+1; i++ {
		air.step(a, false)
	}
	if air.medium != a || air.amount != 1 {
		t.Fatalf("haze never came up: %+v", air)
	}
	last := air.amount * a.Density
	for i := 0; i < 2*fogFadeFrames+3; i++ {
		air.step(b, false)
		d := 0.0
		if air.medium != nil {
			d = air.amount * air.medium.Density
		}
		if math.Abs(d-last) > 0.003 {
			t.Fatalf("density jumped from %.4f to %.4f", last, d)
		}
		last = d
	}
	if air.medium != b || air.amount != 1 {
		t.Fatalf("second medium never came up: %+v", air)
	}
}
