package webgpu

import (
	"fmt"
	"log"
	"math"
	"slices"
	"sort"
	"time"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

const (
	// Grid resolution target, in cells per light. More cells means shorter
	// per-cell lists but a larger offset table and more duplication of lights
	// that straddle cell boundaries.
	lightGridCellsPerLight = 8

	// Caps. The offset table costs one u32 per cell plus one, and the index
	// list repeats a light in every cell its sphere touches, so a handful of
	// very large overlapping lights could otherwise blow up either one.
	lightGridMaxCells   = 32768
	lightGridMaxIndices = 1 << 18

	// A light covering more than 1/lightGridMaxCellShare of the grid goes in
	// the wide list instead of being replicated across that many cells.
	lightGridMaxCellShare = 16

	// The grid ships as [offsets | indices] inside the shared index-table
	// buffer, which also carries the two plane lists.
	lightGridBufWords = lightGridMaxCells + 1 + lightGridMaxIndices

	idxTablesBlockerPlaneBase = maxPrims
	idxTablesLightGridBase    = 2 * maxPrims
	idxTablesWords            = idxTablesLightGridBase + lightGridBufWords
)

// lightGrid is a clustered-shading index: a uniform grid over the union of the
// lights' influence spheres, where every cell lists the lights that can reach
// it. A lit point looks up its own cell instead of scanning every light.
//
// This is exact rather than an approximation. add_point_light_raw already
// returns the surface unchanged for any light farther away than its cull
// radius, so a cell list that includes every sphere overlapping that cell
// cannot change the image — only the work needed to produce it. Scenes here
// reach a few hundred lights (office-sunset has 266, mostly instanced desk and
// server lamps) and the loop ran at every ray hit, which measured at about half
// the frame.
type lightGrid struct {
	Min     vec.V
	InvCell vec.V
	Dim     [3]uint32

	// Wide holds lights that are not worth clustering: they reach across most
	// of the grid, or past its bounds. Every lit point evaluates all of them.
	//
	// Without this split a handful of scene-spanning lights would land in every
	// cell anyway, and worse, their radii would inflate the grid bounds and
	// make the cells too coarse to separate the many small lights. In
	// office-sunset three lights have radius 100-500 against a median of 0.8.
	Wide []uint32

	// Offsets is a CSR row table with cellCount()+1 entries: cell c owns
	// Indices[Offsets[c]:Offsets[c+1]].
	Offsets []uint32
	Indices []uint32

	// Far is the second, coarse grid of a pair (buildLightGridPair): it spans
	// every light's sphere and serves the points outside this one. Nil for a
	// lone grid, whose outside points have only the wide list.
	Far *lightGrid
}

// flat lays the three tables out as [wide | offsets | indices] for the single
// region the shader reads. Metal allows only 32 buffer bindings per stage and
// the megakernel had used them all, so this shares one binding (idx_tables)
// with the plane lists; the shader finds the pieces via params.table_base.
func (g *lightGrid) flat() []uint32 {
	out := make([]uint32, 0, len(g.Wide)+len(g.Offsets)+len(g.Indices))
	out = append(out, g.Wide...)
	out = append(out, g.Offsets...)
	out = append(out, g.Indices...)
	if f := g.Far; f != nil {
		b := math.Float32bits
		out = append(out,
			b(float32(f.Min.X)), b(float32(f.Min.Y)), b(float32(f.Min.Z)),
			b(float32(f.InvCell.X)), b(float32(f.InvCell.Y)), b(float32(f.InvCell.Z)),
			f.Dim[0], f.Dim[1], f.Dim[2])
		out = append(out, f.Offsets...)
		out = append(out, f.Indices...)
	}
	return out
}

// farBase is where the far grid starts inside flat(): lightGridFarHeader words
// (min, 1/cell, dim), its offsets, its indices. 0 means there is none.
func (g *lightGrid) farBase() uint32 {
	if g.Far == nil {
		return 0
	}
	return g.idxBase() + uint32(len(g.Indices))
}

const lightGridFarHeader = 9

// wideCount is how many always-evaluated lights lead flat().
func (g *lightGrid) wideCount() uint32 { return uint32(len(g.Wide)) }

// idxBase is where the clustered light indices start inside flat().
func (g *lightGrid) idxBase() uint32 { return uint32(len(g.Wide) + len(g.Offsets)) }

func (g *lightGrid) cellCount() int {
	return int(g.Dim[0]) * int(g.Dim[1]) * int(g.Dim[2])
}

// setLights repacks the light buffer together with its cluster grid. The grid
// stores indices into c.lights, so updating one without the other would point
// cells at the wrong lights.
func (c *sceneCache) setLights(s *scene.Scene) {
	c.lights = PackLights(s)
	c.rebuildLightGrid(s)
}

// refreshLights repacks the lights after a transform-only change and marks what
// actually needs re-uploading. Doors, documents and NPCs move every frame they
// animate, but they rarely touch a light, so most calls change nothing. When
// lights did change, the grid is kept as long as it still covers them.
func (c *sceneCache) refreshLights(s *scene.Scene) {
	lights := PackLights(s)
	if slices.Equal(lights, c.lights) {
		return
	}
	c.lights = lights
	c.lightsDirty = true
	if !gridCovers(c.gridBasis, lights) {
		c.rebuildLightGrid(s)
		c.gridDirty = true
	}
}

// gridCovers reports whether a grid built from basis is still exact for
// lights. Cells list every light whose sphere reaches them, and the shader
// culls each light by its own radius anyway, so a grid built for a light's
// larger radius stays correct as it shrinks: a lamp fading out keeps its grid.
// Moving a light, growing its reach or changing the count needs a new one.
func gridCovers(basis, lights []GPULight) bool {
	if len(basis) != len(lights) {
		return false
	}
	for i := range lights {
		b, l := &basis[i], &lights[i]
		if b.Pos[0] != l.Pos[0] || b.Pos[1] != l.Pos[1] || b.Pos[2] != l.Pos[2] || l.Falloff[0] > b.Falloff[0] {
			return false
		}
	}
	return true
}

// rebuildLightGrid clusters c.lights and records them as the grid's basis.
func (c *sceneCache) rebuildLightGrid(s *scene.Scene) {
	if c.metal {
		c.lightGrid = buildLightGridPair(c.lights)
	} else {
		c.lightGrid = buildLightGrid(c.lights)
	}
	c.gridBasis = c.lights
	c.gridCulled = 0
	if lightCullEnabled() {
		start := time.Now()
		dropped, kept := cullOccludedLights(&c.lightGrid, c.lights, s)
		c.gridCulled = dropped
		if dropped+kept > 0 {
			log.Printf("light grid: occlusion culled %d of %d cell-light pairs (%.0f%%) in %v",
				dropped, dropped+kept, 100*float64(dropped)/float64(dropped+kept),
				time.Since(start).Round(time.Millisecond))
		}
	}
}

// logLightGrid prints one line that says where the per-point cost actually is.
// The wide count is the number every shaded point evaluates no matter where it
// stands, and on office-sunset it is 74 of 315 -- which is why occlusion
// culling the *clustered* pairs changed nothing measurable. It runs on a full
// cache rebuild only; animation-driven grid refreshes stay quiet.
func (c *sceneCache) logLightGrid() {
	log.Printf("light grid: %d lights (%d wide: %d outside bounds, %d too broad), %d cells, %d pairs",
		len(c.lights), len(c.lightGrid.Wide), lightGridWideEscaped, lightGridWideTooBig,
		c.lightGrid.cellCount(), len(c.lightGrid.Indices)+c.gridCulled)
	if far := c.lightGrid.Far; far != nil {
		g := &c.lightGrid
		log.Printf("light grid: paired; %.1f lights per near cell, %.1f per far cell (%d cells)",
			float64(len(g.Indices))/float64(g.cellCount()), float64(len(far.Indices))/float64(far.cellCount()), far.cellCount())
	}
}

// Set by the last buildLightGrid, for the diagnostic line above.
var lightGridWideEscaped, lightGridWideTooBig int

// uploadLightGrid writes the cluster tables. The grid is only rebuilt when the
// lights change, so this rides along with the light buffer rather than running
// every frame.
func (r *Renderer) uploadLightGrid(g *lightGrid) error {
	flat := g.flat()
	if len(flat) == 0 {
		return nil
	}
	if err := r.wb(r.idxTables, idxTablesLightGridBase*4, u32Bytes(flat)); err != nil {
		return fmt.Errorf("upload light grid: %w", err)
	}
	return nil
}

// singleCellGrid holds every light in one cell that covers all of space, which
// reproduces the unclustered behavior. InvCell of zero maps any point to cell
// zero, so the shader needs no separate "grid disabled" path.
func singleCellGrid(n int) lightGrid {
	wide := make([]uint32, n)
	for i := range wide {
		wide[i] = uint32(i)
	}
	return lightGrid{
		Dim:     [3]uint32{1, 1, 1},
		Wide:    wide,
		Offsets: []uint32{0, 0},
	}
}

// buildLightGrid clusters lights by their influence spheres. It falls back to a
// single cell holding every light when there is nothing to gain or when the
// index list would grow past its cap.
func buildLightGrid(lights []GPULight) lightGrid {
	if len(lights) == 0 {
		return lightGrid{Dim: [3]uint32{1, 1, 1}, Offsets: []uint32{0, 0}}
	}

	radii := make([]float64, len(lights))
	pos := make([]vec.V, len(lights))
	for i := range lights {
		// Falloff.x is the squared cull radius. A light with no reach still
		// occupies the cell it sits in, so a surface exactly at the light
		// position keeps behaving as it did.
		r := math.Sqrt(float64(lights[i].Falloff[0]))
		if math.IsNaN(r) || math.IsInf(r, 0) {
			return singleCellGrid(len(lights))
		}
		radii[i] = r
		pos[i] = vec.V{X: float64(lights[i].Pos[0]), Y: float64(lights[i].Pos[1]), Z: float64(lights[i].Pos[2])}
		if math.IsNaN(pos[i].X) || math.IsInf(pos[i].X, 0) {
			return singleCellGrid(len(lights))
		}
	}

	// Bound the grid by the dense cluster of ordinary lights: their positions
	// plus one typical radius. Using every light instead would let a single
	// distant or scene-spanning one stretch the box far past the geometry,
	// leaving cells too coarse to separate anything — measured on
	// office-sunset, that produced 17 occupied cells instead of thousands.
	//
	// Excluding lights here is safe because anything not fully inside these
	// bounds is classified wide below and evaluated everywhere.
	// Widening this to include every light -- margin = max radius -- moves
	// office-sunset from 74 wide lights to 3, and makes the frame *slower*:
	// 33.9 -> 41.6 ms on the server room. The box then spans the whole scene,
	// the cells coarsen to match, and the occupied ones hold far more lights
	// than before. Fewer wide lights is not the goal; shorter per-point lists
	// is, and a single uniform grid cannot have both here.
	margin := quantile(radii, 0.75)
	lo := vec.V{X: math.Inf(1), Y: math.Inf(1), Z: math.Inf(1)}
	hi := vec.V{X: math.Inf(-1), Y: math.Inf(-1), Z: math.Inf(-1)}
	local := 0
	for i := range lights {
		if radii[i] > margin {
			continue
		}
		lo = minVec(lo, vec.V{X: pos[i].X - margin, Y: pos[i].Y - margin, Z: pos[i].Z - margin})
		hi = maxVec(hi, vec.V{X: pos[i].X + margin, Y: pos[i].Y + margin, Z: pos[i].Z + margin})
		local++
	}
	if local == 0 || math.IsInf(lo.X, 0) {
		return singleCellGrid(len(lights))
	}

	// Grow the bounds by more than the binning pad. The lights that defined
	// these bounds sit exactly on them, and the containment test below adds the
	// pad to their radius, so without slack those lights land right on the
	// boundary and rounding decides whether they stay clustered. In
	// office-sunset that alone moved 89 of 266 lights into the wide list.
	if e := binEpsilon(lo, hi); e > 0 {
		lo = vec.V{X: lo.X - 4*e, Y: lo.Y - 4*e, Z: lo.Z - 4*e}
		hi = vec.V{X: hi.X + 4*e, Y: hi.Y + 4*e, Z: hi.Z + 4*e}
	}

	dim, cell := lightGridShape(lo, hi, local)
	// The grid's real extent is dim*cell, which float32 rounding can leave a
	// hair short of hi. Make that extent authoritative so the containment test
	// below agrees with the cells that actually exist; otherwise lights near
	// the upper edge get pushed into the wide list for no reason.
	hi = vec.V{
		X: lo.X + float64(dim[0])*cell.X,
		Y: lo.Y + float64(dim[1])*cell.Y,
		Z: lo.Z + float64(dim[2])*cell.Z,
	}
	nCells := int(dim[0]) * int(dim[1]) * int(dim[2])
	maxCellsPerLight := maxInt(1, nCells/lightGridMaxCellShare)

	// cellsOf lists the cells a light's sphere actually touches, or nil when it
	// escapes the grid or covers too much of it to be worth clustering.
	eps := binEpsilon(lo, hi)
	cellsOf := func(li int) []int {
		p, r := pos[li], radii[li]+eps
		if p.X-r < lo.X || p.Y-r < lo.Y || p.Z-r < lo.Z ||
			p.X+r > hi.X || p.Y+r > hi.Y || p.Z+r > hi.Z {
			return nil
		}
		i0, i1 := cellSpan(p.X-r, p.X+r, lo.X, cell.X, dim[0])
		j0, j1 := cellSpan(p.Y-r, p.Y+r, lo.Y, cell.Y, dim[1])
		k0, k1 := cellSpan(p.Z-r, p.Z+r, lo.Z, cell.Z, dim[2])
		if (i1-i0+1)*(j1-j0+1)*(k1-k0+1) > maxCellsPerLight {
			return nil
		}
		var out []int
		for k := k0; k <= k1; k++ {
			for j := j0; j <= j1; j++ {
				for i := i0; i <= i1; i++ {
					// The sphere's AABB overlaps this cell, but the sphere may
					// not; the exact test keeps corner cells out of the list
					// and is what holds the lists short.
					if sphereHitsCell(p, r, lo, cell, i, j, k) {
						out = append(out, (k*int(dim[1])+j)*int(dim[0])+i)
					}
				}
			}
		}
		return out
	}

	var wide []uint32
	wideEscaped, wideTooBig := 0, 0
	cells := make([][]int, len(lights))
	total := 0
	for li := range lights {
		c := cellsOf(li)
		if c == nil {
			p, r := pos[li], radii[li]+eps
			if p.X-r < lo.X || p.Y-r < lo.Y || p.Z-r < lo.Z ||
				p.X+r > hi.X || p.Y+r > hi.Y || p.Z+r > hi.Z {
				wideEscaped++
			} else {
				wideTooBig++
			}
			wide = append(wide, uint32(li))
			continue
		}
		cells[li] = c
		total += len(c)
	}
	if total > lightGridMaxIndices {
		return singleCellGrid(len(lights))
	}

	offsets := make([]uint32, nCells+1)
	for _, c := range cells {
		for _, ci := range c {
			offsets[ci+1]++
		}
	}
	for c := 0; c < nCells; c++ {
		offsets[c+1] += offsets[c]
	}
	indices := make([]uint32, total)
	cursor := make([]uint32, nCells)
	for li, c := range cells {
		for _, ci := range c {
			indices[offsets[ci]+cursor[ci]] = uint32(li)
			cursor[ci]++
		}
	}

	if len(wide) > 0 {
		lightGridWideEscaped, lightGridWideTooBig = wideEscaped, wideTooBig
	}
	return lightGrid{
		Min:     lo,
		InvCell: vec.V{X: 1 / cell.X, Y: 1 / cell.Y, Z: 1 / cell.Z},
		Dim:     dim,
		Wide:    wide,
		Offsets: offsets,
		Indices: indices,
	}
}

// lightGridPairCells is the cell budget of each grid of a pair. The cells are
// what keeps the lists short: one grid spanning two places kilometres apart
// (a portal's two sides) at 8 cells a light had cells the size of a house.
const lightGridPairCells = 16384

// buildLightGridPair clusters every light, for a renderer whose shader reads
// both grids (msl/shade.h light_span).
//
// buildLightGrid alone leaves a wide list: the lights that reach past the
// dense cluster's bounds. Every shaded point evaluated all of them, wherever it
// stood -- 89 of office-sunset's 367, most of them small lamps just outside
// the bounds. One grid cannot take them in, because stretching it over them
// coarsens its cells for all the others. Two can: the fine grid keeps its
// bounds and lists, in each cell, the wide lights that reach that cell too;
// the far grid covers everything else, coarsely.
//
// The lights a point evaluates, and their order, are exactly the ones that
// passed the shader's distance cull before: the wide ones first, then the
// rest, each by index. The shadow gate reads the light accumulated so far, so
// the order is part of the image.
func buildLightGridPair(lights []GPULight) lightGrid {
	base := buildLightGrid(lights)
	if len(lights) == 0 || base.InvCell == (vec.V{}) {
		return base // no lights, or an unbounded one: every point needs them all
	}
	order := append([]uint32(nil), base.Wide...)
	isWide := make([]bool, len(lights))
	for _, li := range base.Wide {
		isWide[li] = true
	}
	for li := range lights {
		if !isWide[li] {
			order = append(order, uint32(li))
		}
	}
	// Both grids share the index buffer with each other.
	const budget = (lightGridBufWords - 2*(lightGridMaxCells+1) - lightGridFarHeader) / 2
	lo := base.Min
	hi := vec.V{
		X: lo.X + float64(base.Dim[0])/base.InvCell.X,
		Y: lo.Y + float64(base.Dim[1])/base.InvCell.Y,
		Z: lo.Z + float64(base.Dim[2])/base.InvCell.Z,
	}
	near, ok := gridOver(lights, order, lo, hi, budget)
	if !ok {
		return base
	}
	flo, fhi := lightSphere(&lights[0], 0)
	for i := range lights {
		a, b := lightSphere(&lights[i], 0)
		flo, fhi = minVec(flo, a), maxVec(fhi, b)
	}
	e := 4 * binEpsilon(flo, fhi)
	pad := vec.V{X: e, Y: e, Z: e}
	far, ok := gridOver(lights, order, flo.Sub(pad), fhi.Add(pad), budget)
	if !ok {
		return base
	}
	near.Far = &far
	return near
}

// lightSphere is the box around a light's influence sphere, grown by eps.
func lightSphere(l *GPULight, eps float64) (lo, hi vec.V) {
	r := math.Sqrt(float64(l.Falloff[0])) + eps
	p := vec.V{X: float64(l.Pos[0]), Y: float64(l.Pos[1]), Z: float64(l.Pos[2])}
	rv := vec.V{X: r, Y: r, Z: r}
	return p.Sub(rv), p.Add(rv)
}

// gridOver bins the lights, in the given order, into a grid over [lo, hi],
// each into every cell its sphere reaches. It uses as many cells as
// lightGridPairCells and maxIndices allow; false if none fits.
func gridOver(lights []GPULight, order []uint32, lo, hi vec.V, maxIndices int) (lightGrid, bool) {
	for perLight := maxInt(1, lightGridPairCells/len(lights)); ; perLight /= 4 {
		dim, cell := lightGridShapeN(lo, hi, len(lights)*maxInt(perLight, 1))
		g := lightGrid{Min: lo, Dim: dim, InvCell: vec.V{X: 1 / cell.X, Y: 1 / cell.Y, Z: 1 / cell.Z}}
		if g.bin(lights, order, cell, maxIndices) {
			return g, true
		}
		if perLight <= 1 {
			return lightGrid{}, false
		}
	}
}

// bin fills Offsets and Indices; false once they would pass maxIndices.
func (g *lightGrid) bin(lights []GPULight, order []uint32, cell vec.V, maxIndices int) bool {
	hi := vec.V{X: g.Min.X + float64(g.Dim[0])*cell.X, Y: g.Min.Y + float64(g.Dim[1])*cell.Y, Z: g.Min.Z + float64(g.Dim[2])*cell.Z}
	eps := binEpsilon(g.Min, hi)
	type pair struct{ cell, light uint32 }
	var pairs []pair
	offsets := make([]uint32, g.cellCount()+1)
	for _, li := range order {
		a, b := lightSphere(&lights[li], eps)
		if b.X < g.Min.X || b.Y < g.Min.Y || b.Z < g.Min.Z || a.X > hi.X || a.Y > hi.Y || a.Z > hi.Z {
			continue
		}
		p, r := a.Add(b).Scale(0.5), (b.X-a.X)/2
		i0, i1 := cellSpan(a.X, b.X, g.Min.X, cell.X, g.Dim[0])
		j0, j1 := cellSpan(a.Y, b.Y, g.Min.Y, cell.Y, g.Dim[1])
		k0, k1 := cellSpan(a.Z, b.Z, g.Min.Z, cell.Z, g.Dim[2])
		for k := k0; k <= k1; k++ {
			for j := j0; j <= j1; j++ {
				for i := i0; i <= i1; i++ {
					if sphereHitsCell(p, r, g.Min, cell, i, j, k) {
						ci := uint32((k*int(g.Dim[1])+j)*int(g.Dim[0]) + i)
						pairs = append(pairs, pair{ci, li})
						offsets[ci+1]++
					}
				}
			}
		}
		if len(pairs) > maxIndices {
			return false
		}
	}
	for c := 0; c+1 < len(offsets); c++ {
		offsets[c+1] += offsets[c]
	}
	g.Offsets = offsets
	g.Indices = make([]uint32, len(pairs))
	cursor := append([]uint32(nil), offsets...)
	for _, p := range pairs {
		g.Indices[cursor[p.cell]] = p.light
		cursor[p.cell]++
	}
	return true
}

// quantile returns the q-th quantile of vals without disturbing the caller's
// order.
func quantile(vals []float64, q float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	cp := make([]float64, len(vals))
	copy(cp, vals)
	sort.Float64s(cp)
	i := int(q * float64(len(cp)-1))
	return cp[i]
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// lightGridShape picks cell counts per axis. Cells are kept close to cubic so a
// flat scene does not end up with pancake cells that overlap many lights, and
// the total is held under lightGridMaxCells.
func lightGridShape(lo, hi vec.V, nLights int) (dim [3]uint32, cell vec.V) {
	return lightGridShapeN(lo, hi, nLights*lightGridCellsPerLight)
}

// lightGridShapeN is lightGridShape for a target cell count.
func lightGridShapeN(lo, hi vec.V, target int) (dim [3]uint32, cell vec.V) {
	ext := [3]float64{
		math.Max(hi.X-lo.X, 1e-4),
		math.Max(hi.Y-lo.Y, 1e-4),
		math.Max(hi.Z-lo.Z, 1e-4),
	}
	if target > lightGridMaxCells {
		target = lightGridMaxCells
	}
	if target < 1 {
		target = 1
	}
	// Cubic cell size that would yield `target` cells over this volume.
	size := math.Cbrt(ext[0] * ext[1] * ext[2] / float64(target))
	if size <= 0 || math.IsNaN(size) || math.IsInf(size, 0) {
		size = math.Max(ext[0], math.Max(ext[1], ext[2]))
	}
	for {
		for a := 0; a < 3; a++ {
			d := int(math.Ceil(ext[a] / size))
			if d < 1 {
				d = 1
			}
			dim[a] = uint32(d)
		}
		if int(dim[0])*int(dim[1])*int(dim[2]) <= lightGridMaxCells {
			break
		}
		size *= 1.3
	}
	// The shader receives 1/cell as float32 and multiplies in float32, so bin
	// against the size that reciprocal actually represents. Otherwise Go and
	// the shader disagree about where a cell boundary is, and a light whose
	// sphere ends near one gets filed in the wrong cell.
	//
	// Rounding can shrink a cell, so grow the axis by one to keep dim*cell
	// covering the requested extent.
	for a := 0; a < 3; a++ {
		c := f32CellSize(ext[a] / float64(dim[a]))
		if float64(dim[a])*c < ext[a] {
			dim[a]++
			c = f32CellSize(ext[a] / float64(dim[a]))
		}
		switch a {
		case 0:
			cell.X = c
		case 1:
			cell.Y = c
		case 2:
			cell.Z = c
		}
	}
	return dim, cell
}

// f32CellSize rounds a cell size to what its float32 reciprocal represents,
// matching the shader's arithmetic.
func f32CellSize(size float64) float64 {
	return 1 / float64(float32(1/size))
}

// binEpsilon pads a light's sphere before binning. Go bins in float64 and the
// shader locates cells in float32, so a sphere ending within a few float32 ULPs
// of a cell boundary could otherwise be filed in one cell and looked up in its
// neighbor — a missing light. The pad scales with the coordinates because
// float32 spacing does.
func binEpsilon(lo, hi vec.V) float64 {
	m := math.Max(math.Abs(lo.X), math.Abs(hi.X))
	m = math.Max(m, math.Max(math.Abs(lo.Y), math.Abs(hi.Y)))
	m = math.Max(m, math.Max(math.Abs(lo.Z), math.Abs(hi.Z)))
	return math.Max(1e-3, 1e-4*m)
}

// cellSpan clamps a world-space interval to the grid's cell index range.
func cellSpan(a, b, origin, cell float64, dim uint32) (int, int) {
	i0 := int(math.Floor((a - origin) / cell))
	i1 := int(math.Floor((b - origin) / cell))
	if i0 < 0 {
		i0 = 0
	}
	if i1 > int(dim)-1 {
		i1 = int(dim) - 1
	}
	return i0, i1
}

// sphereHitsCell reports whether a light's influence sphere reaches any part of
// one cell, via the squared distance from the center to the cell box.
func sphereHitsCell(p vec.V, r float64, origin, cell vec.V, i, j, k int) bool {
	d2 := axisGap(p.X, origin.X, cell.X, i) +
		axisGap(p.Y, origin.Y, cell.Y, j) +
		axisGap(p.Z, origin.Z, cell.Z, k)
	return d2 <= r*r
}

// axisGap is the squared distance from p to a cell's extent along one axis, or
// zero when p lies inside it.
func axisGap(p, origin, cell float64, idx int) float64 {
	lo := origin + float64(idx)*cell
	if p < lo {
		return (lo - p) * (lo - p)
	}
	if hi := lo + cell; p > hi {
		return (p - hi) * (p - hi)
	}
	return 0
}
