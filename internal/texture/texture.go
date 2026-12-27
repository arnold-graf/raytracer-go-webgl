// Package texture provides procedural, world-space surface textures evaluated
// at shade time. Every texture is a pure function of the hit point, so there
// are no texture images to store or UV-map: wood, brick, stone, cement and
// marble are all generated from layered Perlin noise.
//
// Textures are referenced by an integer id stored on scene.Surface; the engine
// calls Eval(id, hitPoint, baseAlbedo) for each shaded point. id 0 (None) is a
// no-op that returns baseAlbedo unchanged, so untextured surfaces are free.
package texture

import (
	"math"

	"raytracer/internal/vec"
)

// Texture ids. None must be 0 so the zero value means "untextured".
const (
	None = iota
	Wood
	Brick
	Stone
	Cement
	Marble
	Grass
	Dirt
	Snow
	WallpaperNavy
	WallpaperGreen
	WallpaperRose
	StoneWall
	Paper
	Tiles
	Marble2
	ParquetFloor
	FloralNavy
	FloralGreen
	FloralRose
)

var byName = map[string]int{
	"none":            None,
	"wood":            Wood,
	"brick":           Brick,
	"stone":           Stone,
	"cement":          Cement,
	"marble":          Marble,
	"grass":           Grass,
	"dirt":            Dirt,
	"snow":            Snow,
	"wallpaper_navy":  WallpaperNavy,
	"wallpaper_green": WallpaperGreen,
	"wallpaper_rose":  WallpaperRose,
	"stone_wall":      StoneWall,
	"paper":           Paper,
	"tiles":           Tiles,
	"marble_2":        Marble2,
	"parquet_floor":   ParquetFloor,
	"floral_navy":     FloralNavy,
	"floral_green":    FloralGreen,
	"floral_rose":     FloralRose,
}

// ID resolves a texture name to its id. Ok is false for unknown names.
func ID(name string) (int, bool) {
	id, ok := byName[name]
	if id >= FloralNavy && id <= FloralRose {
		floralWanted.Store(true)
	}
	return id, ok
}

// Eval returns the albedo at world point p for the given texture id. base is
// the surface's configured albedo, used as a tint so a texture can be recolored
// per-surface. For None it is returned unchanged.
func Eval(id int, p, base vec.V) vec.V {
	return EvalWithNormal(id, p, vec.New(0, 0, 1), base)
}

// EvalWithNormal is Eval plus a surface normal, used by orientation-aware
// textures such as stone_wall's triplanar projection.
func EvalWithNormal(id int, p, n, base vec.V) vec.V {
	switch id {
	case Wood:
		return wood(p, base)
	case Brick:
		return brick(p, base)
	case Stone:
		return stone(p, base)
	case Cement:
		return cement(p, base)
	case Marble:
		return marble(p, base)
	case Marble2:
		return marble2(p, base)
	case Grass:
		return grass(p, base)
	case Dirt:
		return dirt(p, base)
	case Snow:
		return snow(p, base)
	case WallpaperNavy, WallpaperGreen, WallpaperRose:
		return wallpaper(p, base, id)
	case FloralNavy, FloralGreen, FloralRose:
		return floral(p, base, id)
	case StoneWall:
		return stoneWall(p, n, base)
	case Paper:
		return paper(p, base)
	case Tiles:
		return tiles(p, n, base, 1, 1)
	case ParquetFloor:
		return parquetFloor(p, n, base)
	default:
		return base
	}
}

func mix(a, b vec.V, t float64) vec.V { return a.Add(b.Sub(a).Scale(t)) }

func smoothstep(e0, e1, x float64) float64 {
	t := (x - e0) / (e1 - e0)
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return t * t * (3 - 2*t)
}

func frac(x float64) float64 { return x - math.Floor(x) }

// cellRand returns a stable pseudo-random value in [0,1) for a grid cell,
// decorrelated by seed. Used to give each brick its own identity.
//
// It is an integer bit-mixing hash rather than the more common
// frac(sin(...)*43758) trick: that chaotic sine diverges wildly between Go's
// float64 and the GPU's float32 (the argument is large, so a sub-ulp input
// difference flips the result), which made brick walls impossible to match on
// the GPU. Integer wrap-around arithmetic is identical on both, so the shader's
// port in internal/metal/msl (cell_rand) reproduces this bit-for-bit. The cell
// coordinates and seed are always small integers, passed as float64 for a
// convenient call site.
func cellRand(c, r, seed float64) float64 {
	h := uint32(int32(c))*0x27d4eb2d + uint32(int32(r))*0x9e3779b1 + uint32(int32(seed))*0x85ebca6b
	h ^= h >> 15
	h *= 0x2c1b3c6d
	h ^= h >> 13
	h *= 0x297a2d39
	h ^= h >> 16
	// Keep only the top 24 bits so the value is exactly representable in f32,
	// matching the GPU division.
	return float64(h>>8) / float64(1<<24)
}

// wood: concentric growth rings around the X axis, warped by turbulence so the
// grain wobbles. Grain runs along X (boards lying along X look natural).
func wood(p, tint vec.V) vec.V {
	const ringFreq = 2.2
	dist := math.Hypot(p.Y, p.Z)
	g := dist*ringFreq + 0.6*turbulence(p.X*0.6, p.Y*1.5, p.Z*1.5, 4)
	rings := 0.5 + 0.5*math.Sin(g*2*math.Pi*math.Pi)
	light := vec.New(0.58, 0.38, 0.19)
	dark := vec.New(0.33, 0.19, 0.09)
	// A little fine streaking along the grain.
	streak := 0.85 + 0.15*perlin(p.X*12, p.Y*2, p.Z*2)
	return mix(dark, light, rings).Scale(streak).Mul(tint)
}

// brickPalette is a set of dark, earthy fired-clay tones. Each brick draws one
// at random and then jitters it, so the wall reads as many individual bricks.
var brickPalette = [...]vec.V{
	{X: 0.28, Y: 0.10, Z: 0.07}, // standard red
	{X: 0.22, Y: 0.08, Z: 0.06}, // deep red-brown
	{X: 0.34, Y: 0.15, Z: 0.09}, // terracotta
	{X: 0.18, Y: 0.09, Z: 0.07}, // dark brown
	{X: 0.13, Y: 0.07, Z: 0.06}, // sooty / charred
	{X: 0.25, Y: 0.13, Z: 0.10}, // tan-brown
}

// brick: staggered courses with mortar gaps. Every brick gets, from a stable
// per-cell hash: a palette color, brightness/desaturation jitter, a "decay"
// amount that drives weathering stains, surface grain, cracks, and eroded
// (irregular, widened) edges. Pattern lies in the X (horizontal) / Y (vertical)
// plane, suitable for walls.
func brick(p, tint vec.V) vec.V {
	const (
		brickW = 0.5
		brickH = 0.22
		mortar = 0.05
	)
	row := math.Floor(p.Y / brickH)
	x := p.X
	if int(row)&1 == 1 {
		x += brickW * 0.5 // offset every other course
	}
	col := math.Floor(x / brickW)

	// Per-brick stable randoms, each decorrelated by seed.
	pick := cellRand(col, row, 1)
	bright := cellRand(col, row, 2)
	desat := cellRand(col, row, 3)
	decay := cellRand(col, row, 4)
	decay *= decay // bias toward fewer heavily-decayed bricks

	// Base color: palette pick + per-brick brightness jitter (only ever darkens
	// below the palette value, never brightens it) and per-channel hue jitter.
	base := brickPalette[int(pick*float64(len(brickPalette)))]
	base = base.Scale(0.5 + 0.45*bright)
	base.X *= 0.88 + 0.24*cellRand(col, row, 5)
	base.Y *= 0.85 + 0.30*cellRand(col, row, 6)
	base.Z *= 0.85 + 0.30*cellRand(col, row, 7)
	g := (base.X + base.Y + base.Z) / 3
	base = mix(base, vec.New(g, g, g), 0.5*desat*decay)

	// Surface texture: two scales of mottling plus fine grain, then low-frequency
	// blotchy weathering that darkens decayed bricks unevenly.
	mottle := 0.78 + 0.22*fbm(p.X*9+col*4, p.Y*9+row*4, p.Z*9, 3)
	grain := 0.78 + 0.22*fbm(p.X*40, p.Y*40, p.Z*40, 4)
	stain := fbm(p.X*5+col*7.3, p.Y*5+row*3.1, p.Z*5, 4) // ~[-1,1]
	weather := 1 - decay*0.55*smoothstep(-0.3, 0.6, stain)
	face := base.Scale(mottle * grain * weather * (1 - 0.3*decay))

	// Cracks: thin dark fissures, far more prominent on decayed bricks.
	crack := smoothstep(0.5, 0.72, turbulence(p.X*9+col, p.Y*9+row, p.Z*9, 4))
	face = face.Scale(1 - 0.7*crack*(0.25+0.75*decay))

	// Mortar: dark, dirty gray, and noisy.
	mortarCol := vec.New(0.20, 0.19, 0.17).Scale(0.75 + 0.4*fbm(p.X*7, p.Y*7, p.Z*7, 3))

	// Brick face mask with eroded edges: decayed bricks have wider, irregular
	// mortar gaps as their edges crumble away.
	mx := mortar / brickW
	my := mortar / brickH
	erode := 1 + 3*decay
	ex := mx * erode * (0.8 + 0.4*perlin(p.X*15, p.Y*15, p.Z*15))
	ey := my * erode * (0.8 + 0.4*perlin(p.X*15+5, p.Y*15+5, p.Z*15))
	fx := frac(x / brickW)
	fy := frac(p.Y / brickH)
	mask := smoothstep(0, ex, fx) * smoothstep(0, ex, 1-fx) *
		smoothstep(0, ey, fy) * smoothstep(0, ey, 1-fy)

	return mix(mortarCol, face, mask).Mul(tint)
}

// stone: mottled, multi-scale fBm with subtle cell-edge darkening for a rough
// natural stone / granite look.
func stone(p, tint vec.V) vec.V {
	n := 0.5 + 0.5*fbm(p.X*1.5, p.Y*1.5, p.Z*1.5, 5)
	light := vec.New(0.60, 0.58, 0.54)
	dark := vec.New(0.34, 0.33, 0.31)
	c := mix(dark, light, n)
	// Darken thin seams where high-frequency noise crosses zero.
	seam := math.Abs(perlin(p.X*6, p.Y*6, p.Z*6))
	c = c.Scale(0.7 + 0.3*smoothstep(0.02, 0.12, seam))
	return c.Mul(tint)
}

// cement: low-contrast gray with fine speckle; a calm, flat surface.
func cement(p, tint vec.V) vec.V {
	n := fbm(p.X*4, p.Y*4, p.Z*4, 4)
	speck := 0.5 + 0.5*perlin(p.X*40, p.Y*40, p.Z*40)
	g := 0.62 + 0.06*n + 0.03*(speck-0.5)
	return vec.New(g, g, g*0.99).Mul(tint)
}

// paper: warm off-white sheet with subtle fiber grain for document edges/back.
func paper(p, tint vec.V) vec.V {
	fiber := fbm(p.X*18, p.Y*18, p.Z*18, 3)
	grain := 0.5 + 0.5*perlin(p.X*80, p.Y*80, p.Z*80)
	base := vec.New(0.96, 0.94, 0.90)
	c := base.Scale(0.92 + 0.08*fiber)
	c = c.Scale(0.95 + 0.05*grain)
	return c.Mul(tint)
}

// marble: classic turbulence-warped sine veining.
func marble(p, tint vec.V) vec.V {
	t := turbulence(p.X*1.2, p.Y*1.2, p.Z*1.2, 5)
	veins := 0.5 + 0.5*math.Sin((p.X+p.Z)*1.5+6.0*t)
	base := vec.New(0.85, 0.85, 0.88)
	vein := vec.New(0.18, 0.18, 0.22)
	return mix(vein, base, math.Pow(veins, 0.6)).Mul(tint)
}

// marble2: domain-warped, multi-orientation veining with patchy density so large
// surfaces do not read as regular diagonal stripes.
func marble2(p, tint vec.V) vec.V {
	qx := p.X + 1.2*fbm(p.X*0.35, p.Y*0.35, p.Z*0.35, 4)
	qz := p.Z + 1.2*fbm(p.X*0.35+5.2, p.Y*0.35, p.Z*0.35+1.7, 4)

	angle := fbm(p.X*0.08, p.Y*0.08, p.Z*0.08, 3) * math.Pi
	coord := qx*math.Cos(angle) + qz*math.Sin(angle)

	t1 := turbulence(qx*0.7, p.Y*0.7, qz*0.7, 5)
	t2 := turbulence(qx*0.6+3.1, p.Y*0.6, qz*0.6+2.4, 5)
	v1 := 0.5 + 0.5*math.Sin(coord*1.0+4.0*t1)
	v2 := 0.5 + 0.5*math.Sin((qx*0.6-qz*0.8+p.Y*0.3)*0.9+3.5*t2)
	veins := math.Min(v1, v2)

	density := 0.35 + 0.65*(0.5+0.5*fbm(p.X*0.12, p.Y*0.12, p.Z*0.12, 3))
	veins = 1.0 - density*(1.0-veins)

	sharp := 0.45 + 0.35*(0.5+0.5*fbm(p.X*0.25, p.Y*0.25, p.Z*0.25, 2))
	baseVar := 0.95 + 0.05*(0.5+0.5*fbm(p.X*0.2, p.Y*0.2, p.Z*0.2, 2))
	base := vec.New(0.85, 0.85, 0.88).Scale(baseVar)
	vein := vec.New(0.18, 0.18, 0.22)
	return mix(vein, base, math.Pow(veins, sharp)).Mul(tint)
}

// grass: mottled lush/dry green with fine blade speckle. Tuned for large
// world-space areas (terrain), so it uses low base frequencies.
func grass(p, tint vec.V) vec.V {
	patch := fbm(p.X*0.6, p.Y*0.6, p.Z*0.6, 3) // large lush/dry patches
	blade := 0.5 + 0.5*perlin(p.X*9, p.Y*9, p.Z*9)
	lush := vec.New(0.12, 0.30, 0.08)
	dry := vec.New(0.36, 0.34, 0.13)
	c := mix(lush, dry, smoothstep(-0.25, 0.5, patch))
	c = c.Scale(0.78 + 0.22*blade)
	return c.Mul(tint)
}

// dirt: earthy brown with clumpy noise.
func dirt(p, tint vec.V) vec.V {
	n := 0.5 + 0.5*fbm(p.X*3, p.Y*3, p.Z*3, 4)
	base := vec.New(0.26, 0.17, 0.10)
	dark := vec.New(0.15, 0.10, 0.06)
	return mix(dark, base, n).Mul(tint)
}

// stoneWallPalette: natural limestone/sandstone rubble tones — light greys and
// warm beiges. Each stone draws one and then jitters it.
var stoneWallPalette = [...]vec.V{
	{X: 0.80, Y: 0.79, Z: 0.76}, // light grey
	{X: 0.78, Y: 0.73, Z: 0.62}, // pale beige
	{X: 0.64, Y: 0.63, Z: 0.60}, // mid grey
	{X: 0.72, Y: 0.66, Z: 0.54}, // warm tan
	{X: 0.74, Y: 0.71, Z: 0.66}, // light warm grey
	{X: 0.55, Y: 0.54, Z: 0.52}, // darker grey
}

// stoneWall2D: irregular natural-stone masonry (rubble wall). A Worley/Voronoi
// cellular pattern makes each cell a rounded stone; sandy mortar fills the gaps
// where two cells are nearly equidistant (small F2-F1). Each stone takes a
// stable palette color from its owning cell plus brightness/hue jitter, fBm
// surface mottling, and a center-bright relief gradient so it reads as rounded.
func stoneWall2D(p vec.V, u, v float64) vec.V {
	const cell = 0.34 // average stone size in world units
	u /= cell
	v /= cell
	cu := math.Floor(u)
	cv := math.Floor(v)
	fu := u - cu
	fv := v - cv

	// Find the nearest (F1) and second-nearest (F2) jittered feature points in
	// the 3x3 neighborhood; the nearest point's cell owns this stone.
	f1, f2 := 1e9, 1e9
	var ox, oy float64
	for j := -1; j <= 1; j++ {
		for i := -1; i <= 1; i++ {
			cx := cu + float64(i)
			cy := cv + float64(j)
			px := float64(i) + cellRand(cx, cy, 11)
			py := float64(j) + cellRand(cx, cy, 12)
			dx := px - fu
			dy := py - fv
			d := math.Sqrt(dx*dx + dy*dy)
			if d < f1 {
				f2, f1, ox, oy = f1, d, cx, cy
			} else if d < f2 {
				f2 = d
			}
		}
	}
	edge := f2 - f1

	// Per-stone color from the owning cell.
	pick := cellRand(ox, oy, 1)
	bright := cellRand(ox, oy, 2)
	base := stoneWallPalette[int(pick*float64(len(stoneWallPalette)))]
	base = base.Scale(0.62 + 0.55*bright)
	base.X *= 0.94 + 0.12*cellRand(ox, oy, 5)
	base.Y *= 0.94 + 0.12*cellRand(ox, oy, 6)
	base.Z *= 0.92 + 0.14*cellRand(ox, oy, 7)

	// Surface: mottling decorrelated per stone plus fine grain.
	mottle := 0.84 + 0.16*fbm(p.X*7+ox*3, p.Y*7+oy*3, p.Z*7, 4)
	grain := 0.90 + 0.10*fbm(p.X*32, p.Y*32, p.Z*32, 3)
	// Relief: a gentle center-bright gradient (darker toward the rim, from the
	// distance f1 to the stone's own feature point) for a subtly rounded look.
	// No separate contact-shadow band, so neighbouring stones are divided by a
	// single mortar line rather than a doubled edge.
	relief := 1 - 0.18*smoothstep(0.05, 0.5, f1)
	face := base.Scale(mottle * grain * relief)

	// Sandy mortar in the gaps, much darker than the stones so it reads as a
	// recessed shadow line between them.
	mortarCol := vec.New(0.40, 0.37, 0.31).Scale(0.78 + 0.30*fbm(p.X*6, p.Y*6, p.Z*6, 3))

	mask := smoothstep(0.02, 0.12, edge)
	return mix(mortarCol, face, mask)
}

// stoneWall uses triplanar projection: XY for +/-Z faces, ZY for +/-X faces,
// and XZ for floors/ceilings. Axis-aligned walls choose a single projection;
// curved or slanted surfaces blend by the absolute normal.
func stoneWall(p, n, tint vec.V) vec.V {
	aw := vec.New(math.Abs(n.X), math.Abs(n.Y), math.Abs(n.Z))
	// Sharpen the weights so box-like surfaces stay crisp near edges while still
	// blending smoothly on curved geometry.
	aw = vec.New(aw.X*aw.X*aw.X*aw.X, aw.Y*aw.Y*aw.Y*aw.Y, aw.Z*aw.Z*aw.Z*aw.Z)
	sum := aw.X + aw.Y + aw.Z
	if sum == 0 {
		return stoneWall2D(p, p.X, p.Y).Mul(tint)
	}
	xProj := stoneWall2D(p, p.Z, p.Y).Scale(aw.X)
	yProj := stoneWall2D(p, p.X, p.Z).Scale(aw.Y)
	zProj := stoneWall2D(p, p.X, p.Y).Scale(aw.Z)
	return xProj.Add(yProj).Add(zProj).Scale(1 / sum).Mul(tint)
}

// tiles2D is a regular grid of square tiles with recessed mortar gaps.
func tiles2D(tileW, tileH, u, v float64) vec.V {
	if tileW <= 0 {
		tileW = 1
	}
	if tileH <= 0 {
		tileH = 1
	}
	fu := frac(u / tileW)
	fv := frac(v / tileH)
	col := math.Floor(u / tileW)
	row := math.Floor(v / tileH)
	edge := math.Min(math.Min(fu, 1-fu), math.Min(fv, 1-fv))
	mask := smoothstep(0.02, 0.08, edge)
	bright := cellRand(col, row, 2)
	base := vec.New(0.75, 0.73, 0.70).Scale(0.85 + 0.2*bright)
	mottle := 0.88 + 0.12*fbm(col*3.1, row*2.7, col+row, 3)
	face := base.Scale(mottle)
	mortarCol := vec.New(0.28, 0.27, 0.25).Scale(0.8 + 0.25*fbm(col*5, row*5, 0, 3))
	return mix(mortarCol, face, mask)
}

func tiles(p, n, tint vec.V, tileW, tileH float64) vec.V {
	aw := vec.New(math.Abs(n.X), math.Abs(n.Y), math.Abs(n.Z))
	aw = vec.New(aw.X*aw.X*aw.X*aw.X, aw.Y*aw.Y*aw.Y*aw.Y, aw.Z*aw.Z*aw.Z*aw.Z)
	sum := aw.X + aw.Y + aw.Z
	if sum == 0 {
		return tiles2D(tileW, tileH, p.X, p.Y).Mul(tint)
	}
	xProj := tiles2D(tileW, tileH, p.Z, p.Y).Scale(aw.X)
	yProj := tiles2D(tileW, tileH, p.X, p.Z).Scale(aw.Y)
	zProj := tiles2D(tileW, tileH, p.X, p.Y).Scale(aw.Z)
	return xProj.Add(yProj).Add(zProj).Scale(1 / sum).Mul(tint)
}

const (
	parquetPlankLen = 0.40
	parquetPlankWid = 0.10
	parquetMortar   = 0.004
)

// parquetPalette: warm oak / honey parquet tones. Each plank draws one and jitters it.
var parquetPalette = [...]vec.V{
	{X: 0.58, Y: 0.42, Z: 0.24},
	{X: 0.52, Y: 0.38, Z: 0.22},
	{X: 0.54, Y: 0.40, Z: 0.26},
	{X: 0.48, Y: 0.34, Z: 0.20},
	{X: 0.46, Y: 0.32, Z: 0.18},
}

// parquetPlankUV maps world (u,v) to herringbone plank coordinates.
// A 45° rotation puts the Fischgrät zigzag along the room axes; in that
// frame,  n×1  and  1×n  rectangles form L-pairs (Blindman67 / SO 44081551):
// when (x+y) mod 2n == 0 a horizontal plank is at (x,y) and a vertical
// plank at (x+n,y), so adjacent tips meet at 90°.
func parquetPlankUV(u, v float64) (col, row, fu, fv float64) {
	s := math.Sqrt2 * 0.5
	return parquetHerringbone((u+v)*s, (-u+v)*s, parquetPlankLen, parquetPlankWid)
}

// parquetHerringbone locates the n:1 herringbone plank containing (u,v)
// in plank-width units. fu runs along the plank, fv across it.
func parquetHerringbone(u, v, plankLen, plankWid float64) (col, row, fu, fv float64) {
	n := plankLen / plankWid
	px := u / plankWid
	py := v / plankWid
	i := math.Floor(px)
	j := math.Floor(py)
	period := n * 2
	r := i + j
	r -= period * math.Floor(r/period)
	if r < n {
		sx := i - r
		col, row = sx, j
		fu = (px - sx) / n
		fv = py - j
		return col, row, fu, fv
	}
	k := r - n
	sy := j - k
	col, row = i, sy
	fu = (py - sy) / n
	fv = px - i
	return col, row, fu, fv
}

func parquetPlankMask(fu, fv float64) float64 {
	mx := parquetMortar / parquetPlankLen
	my := parquetMortar / parquetPlankWid
	return smoothstep(0, mx, fu) * smoothstep(0, mx, 1-fu) *
		smoothstep(0, my, fv) * smoothstep(0, my, 1-fv)
}

// parquetWoodGrain returns plank-local wood color; grain runs along plank length.
func parquetWoodGrain(p vec.V, col, row, fu, fv float64) vec.V {
	along := (col + fu) * parquetPlankLen
	across := (row + fv) * parquetPlankWid

	pick := cellRand(col, row, 1)
	bright := cellRand(col, row, 2)
	base := parquetPalette[int(pick*float64(len(parquetPalette)))]
	base = base.Scale(0.72 + 0.45*bright)
	base.X *= 0.94 + 0.12*cellRand(col, row, 5)
	base.Y *= 0.92 + 0.14*cellRand(col, row, 6)
	base.Z *= 0.90 + 0.16*cellRand(col, row, 7)

	g := along*4.5 + 0.55*turbulence(along*0.7, across*10+col*2, row*1.3+p.Y, 4)
	rings := 0.5 + 0.5*math.Sin(g*2*math.Pi*math.Pi)
	light := vec.New(0.62, 0.46, 0.28)
	dark := vec.New(0.36, 0.24, 0.13)
	face := mix(dark, light, rings).Mul(base)
	streak := 0.88 + 0.12*fbm(along*18, across*6+p.X, p.Z*3, 4)
	mottle := 0.92 + 0.08*fbm(p.X*8+col*2, p.Y*8, p.Z*8+row*2, 3)
	return face.Scale(streak * mottle)
}

func parquetFloor2D(p vec.V, u, v float64) vec.V {
	col, row, fu, fv := parquetPlankUV(u, v)
	mask := parquetPlankMask(fu, fv)
	face := parquetWoodGrain(p, col, row, fu, fv)
	gapCol := vec.New(0.20, 0.17, 0.13).Scale(0.82 + 0.28*fbm(p.X*12, p.Y*12, p.Z*12, 3))
	return mix(gapCol, face, mask)
}

// parquetHeight2D is the height field for parquet_floor normal-map bumping.
func parquetHeight2D(u, v float64) float64 {
	_, _, fu, fv := parquetPlankUV(u, v)
	mask := parquetPlankMask(fu, fv)
	col, row, _, _ := parquetPlankUV(u, v)
	along := (col + fu) * parquetPlankLen
	across := (row + fv) * parquetPlankWid
	grain := 0.03 * perlin(along*28, across*5, col+row*0.7)
	return mask * (0.94 + grain)
}

func parquetFloor(p, n, tint vec.V) vec.V {
	aw := vec.New(math.Abs(n.X), math.Abs(n.Y), math.Abs(n.Z))
	aw = vec.New(aw.X*aw.X*aw.X*aw.X, aw.Y*aw.Y*aw.Y*aw.Y, aw.Z*aw.Z*aw.Z*aw.Z)
	sum := aw.X + aw.Y + aw.Z
	if sum == 0 {
		return parquetFloor2D(p, p.X, p.Y).Mul(tint)
	}
	xProj := parquetFloor2D(p, p.Z, p.Y).Scale(aw.X)
	yProj := parquetFloor2D(p, p.X, p.Z).Scale(aw.Y)
	zProj := parquetFloor2D(p, p.X, p.Y).Scale(aw.Z)
	return xProj.Add(yProj).Add(zProj).Scale(1 / sum).Mul(tint)
}

// snow: bright, faintly blue, with subtle drift mottling and a sparse sparkle.
func snow(p, tint vec.V) vec.V {
	drift := 0.5 + 0.5*fbm(p.X*1.5, p.Y*1.5, p.Z*1.5, 3)
	sparkle := perlin(p.X*55, p.Y*55, p.Z*55)
	v := 0.86 + 0.10*drift
	c := vec.New(v*0.97, v*0.99, math.Min(1, v*1.04))
	if sparkle > 0.85 {
		c = c.Scale(1.12) // occasional glint
	}
	return c.Mul(tint)
}
