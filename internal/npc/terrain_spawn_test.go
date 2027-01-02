package npc

import (
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

func TestSpawnWithoutHeightStandsOnHill(t *testing.T) {
	sc := &scene.Scene{Terrains: []scene.Terrain{{SizeX: 20, SizeZ: 20, Base: 4}}}
	sc.PrepareTerrains()
	if p := onTerrain(sc, vec.New(10, 0, 10)); p.Y != 4 {
		t.Errorf("spawn at height %g, want 4", p.Y)
	}
	if p := onTerrain(sc, vec.New(10, 1, 10)); p.Y != 1 { // a cellar under it, say
		t.Errorf("an authored height became %g", p.Y)
	}
}
