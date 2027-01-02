package scene

import "testing"

// Two height fields side by side: each answers for its own ground only, so the
// edge of a high one does not hide a low one.
func TestTerrainHeightAtAsksTheTerrainThere(t *testing.T) {
	s := &Scene{Terrains: []Terrain{
		{OriginX: 0, OriginZ: 0, SizeX: 10, SizeZ: 10, Base: 3},
		{OriginX: 0, OriginZ: 10, SizeX: 10, SizeZ: 10, Base: -2},
	}}
	s.PrepareTerrains()
	for _, c := range []struct{ z, want float64 }{{5, 3}, {15, -2}, {10, 3}, {25, 3}} {
		if h, ok := s.TerrainHeightAt(5, c.z); !ok || h < c.want-1e-6 || h > c.want+1e-6 {
			t.Errorf("height at z = %g: %g, %v, want %g", c.z, h, ok, c.want)
		}
	}
}
