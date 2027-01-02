package joltphys

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/scene"
	"raytracer/internal/sceneio"
)

func TestPhysicsTerrainRegionIsland(t *testing.T) {
	sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "island.toml"))
	if err != nil {
		t.Fatal(err)
	}
	ter := &sc.Terrains[0]
	x0, z0, x1, z1 := physicsTerrainRegion(ter)
	sx, sz := x1-x0, z1-z0
	if sx > 850 || sz > 850 {
		t.Fatalf("island physics region %.0f×%.0f m, want landmass clip not full 4000 m", sx, sz)
	}
	if sx < 700 || sz < 700 {
		t.Fatalf("island physics region %.0f×%.0f m too small", sx, sz)
	}
}

func TestPhysicsTerrainMeshUsesHeight(t *testing.T) {
	sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "island.toml"))
	if err != nil {
		t.Fatal(err)
	}
	ter := &sc.Terrains[0]
	ter.Prepare()
	verts, _ := physicsTerrainMesh(ter)
	if len(verts) == 0 {
		t.Fatal("expected physics mesh")
	}
	for _, v := range verts {
		want := ter.Height(float64(v.X), float64(v.Z))
		if math.Abs(float64(v.Y)-want) > 1e-3 {
			t.Fatalf("vertex (%.1f,%.1f): mesh y=%.3f Height()=%.3f", v.X, v.Z, v.Y, want)
		}
	}
}

func TestIslandSpawnAbovePhysicsTerrain(t *testing.T) {
	sc, err := sceneio.Load(filepath.Join("..", "..", "scenes", "island.toml"))
	if err != nil {
		t.Fatal(err)
	}
	ter := &sc.Terrains[0]
	ter.Prepare()
	verts, indices := physicsTerrainMesh(ter)

	px, pz := 0.0, 144.0
	ground := ter.Height(px, pz)
	t.Logf("ground at spawn (%.0f,%.0f): %.2f, physics verts=%d tris=%d",
		px, pz, ground, len(verts), len(indices)/3)

	// Sample triangle planes near spawn; mesh should be within ~1 m of analytic ground.
	minY := math.Inf(1)
	for j := 0; j < len(indices); j += 3 {
		v0, v1, v2 := verts[indices[j]], verts[indices[j+1]], verts[indices[j+2]]
		for _, v := range [3]jolt.Vec3{v0, v1, v2} {
			d := math.Hypot(float64(v.X)-px, float64(v.Z)-pz)
			if d < 8 {
				y := triangleYAt(v0, v1, v2, px, pz)
				if y < minY {
					minY = y
				}
			}
		}
	}
	if minY < ground-1.5 {
		t.Fatalf("physics mesh near spawn min y=%.2f, ground=%.2f (gap %.2f)", minY, ground, ground-minY)
	}
}

// triangleYAt returns the Y of the triangle plane at (x,z), or NaN if outside.
func triangleYAt(v0, v1, v2 jolt.Vec3, x, z float64) float64 {
	// Barycentric test in XZ; if inside, interpolate Y.
	ax, az := float64(v0.X), float64(v0.Z)
	bx, bz := float64(v1.X), float64(v1.Z)
	cx, cz := float64(v2.X), float64(v2.Z)
	denom := (bz-cz)*(ax-cx) + (cx-bx)*(az-cz)
	if math.Abs(denom) < 1e-9 {
		return math.NaN()
	}
	w0 := ((bz-cz)*(x-cx) + (cx-bx)*(z-cz)) / denom
	w1 := ((cz-az)*(x-cx) + (ax-cx)*(z-cz)) / denom
	w2 := 1 - w0 - w1
	if w0 < -0.01 || w1 < -0.01 || w2 < -0.01 {
		return math.NaN()
	}
	return w0*float64(v0.Y) + w1*float64(v1.Y) + w2*float64(v2.Y)
}

// A pit with steep sides, as under a cellar, has a level floor right up to its
// foot in the physics mesh too: no triangle may bridge the slope.
func TestPhysicsTerrainPitFloorIsLevel(t *testing.T) {
	ter := &scene.Terrain{OriginX: -40, OriginZ: -40, SizeX: 80, SizeZ: 80, GridCell: 0.5,
		Pads: []scene.TerrainPad{
			{HalfX: 200, HalfZ: 200, Margin: 3, Absolute: true},
			{CenterX: 1.3, CenterZ: 2.2, HalfX: 7.6, HalfZ: 2.6, Level: -3.5, Margin: 0.6, Absolute: true},
		}}
	ter.Prepare()
	verts, idx := physicsTerrainMesh(ter)
	const foot = 0.5 // one render cell
	in := func(x, z, grow float64) bool {
		return math.Abs(x-1.3) < 7.6+grow && math.Abs(z-2.2) < 2.6+grow
	}
	floor := 0
	for i := 0; i < len(idx); i += 3 {
		var x, z float64
		lo, hi := math.Inf(1), math.Inf(-1)
		for _, k := range idx[i : i+3] {
			v := verts[k]
			x, z = x+float64(v.X)/3, z+float64(v.Z)/3
			lo, hi = min(lo, float64(v.Y)), max(hi, float64(v.Y))
		}
		if in(x, z, -foot) {
			floor++
			if hi > -3.49 {
				t.Errorf("floor triangle at (%.2f, %.2f) rises to %.2f", x, z, hi)
			}
		}
		if !in(x, z, 0.6+2*foot) && lo < -0.01 {
			t.Errorf("ground outside the pit at (%.2f, %.2f) sinks to %.2f", x, z, lo)
		}
	}
	if floor == 0 {
		t.Fatal("no triangles on the pit's floor")
	}
}

// A terrain with an authored grid_cell collides as finely: a crater two metres
// across is a hollow to walk into, not a picture on flat ground.
func TestPhysicsTerrainKeepsCraters(t *testing.T) {
	ter := &scene.Terrain{SizeX: 100, SizeZ: 100, GridCell: 0.5,
		Features: []scene.TerrainFeature{{PosX: 51.2, PosZ: 48.7, Height: -1.5, Width: 1.5, Steepness: 2}}}
	ter.Prepare()
	verts, _ := physicsTerrainMesh(ter)
	low := 0.0
	for _, v := range verts {
		low = math.Min(low, float64(v.Y))
	}
	if low > -1.2 {
		t.Fatalf("lowest collision vertex %.2f, want about -1.5", low)
	}
}
