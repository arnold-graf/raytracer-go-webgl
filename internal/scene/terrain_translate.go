package scene

// Translate moves the height field by (dx, dz) in the ground plane: its
// origin and every feature, pad, zone and island that is stored in world
// coordinates. The baked grids are marked stale and rebuilt on the next
// PrepareTerrains. Used to place a portal cell's terrain away from the other
// cells (sceneio's cell loading).
func (t *Terrain) Translate(dx, dz float64) {
	if dx == 0 && dz == 0 {
		return
	}
	t.OriginX += dx
	t.OriginZ += dz
	for i := range t.Features {
		t.Features[i].PosX += dx
		t.Features[i].PosZ += dz
	}
	for i := range t.Pads {
		t.Pads[i].CenterX += dx
		t.Pads[i].CenterZ += dz
	}
	for i := range t.Zones {
		for j := range t.Zones[i].Vertices {
			t.Zones[i].Vertices[j].X += dx
			t.Zones[i].Vertices[j].Z += dz
		}
	}
	t.Island.CenterX += dx
	t.Island.CenterZ += dz
	t.stale = true
}
