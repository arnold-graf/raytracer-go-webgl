package sceneio

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// portalDTO is [[portal]] (plans/portals.md): a rectangular opening that
// shows, and leads to, the portal named by link. The opening is placed like a
// [[box]] face: pos/center/anchor with width and height in the local XY
// plane, facing -Z, turned by rotate_x/y/z about its centre.
//
//	link = "#other"                       another portal in the same level
//	link = "../elsewhere.toml#other"      a portal in another level, which is
//	                                      loaded alongside this one (a cell)
type portalDTO struct {
	ID string `toml:"id"`
	placementDTO
	Size   *vec3   `toml:"size"`
	Width  float64 `toml:"width"`
	Height float64 `toml:"height"`
	Depth  float64 `toml:"depth"`
	Link   string  `toml:"link"`
	// Albedo is the opening's colour once a ray has gone through too many
	// portals to follow it further (emissive).
	Albedo *vec3 `toml:"albedo"`
	transformDTO
}

// portalThickness is the opening's box depth: thin enough to be a surface,
// thick enough to be hit from either side.
const portalThickness = 0.004

func (d portalDTO) build(parentDir string) (scene.Box, scene.PortalFrame, error) {
	if d.ID == "" {
		return scene.Box{}, scene.PortalFrame{}, fmt.Errorf("missing id")
	}
	file, id, ok := strings.Cut(d.Link, "#")
	if !ok || id == "" {
		return scene.Box{}, scene.PortalFrame{}, fmt.Errorf("link %q: want \"#portal_id\" or \"level.toml#portal_id\"", d.Link)
	}
	if file != "" {
		if !filepath.IsAbs(file) {
			file = filepath.Join(parentDir, file)
		}
		abs, err := filepath.Abs(file)
		if err != nil {
			return scene.Box{}, scene.PortalFrame{}, err
		}
		file = abs
	}
	w, h, _, err := extentSize(d.Size, d.Width, d.Height, d.Depth)
	if err != nil {
		return scene.Box{}, scene.PortalFrame{}, err
	}
	if w <= 0 || h <= 0 {
		return scene.Box{}, scene.PortalFrame{}, fmt.Errorf("width and height must be positive")
	}
	px, py, pz, err := d.placementDTO.corner(w, h, portalThickness)
	if err != nil {
		return scene.Box{}, scene.PortalFrame{}, err
	}
	lo := vec.New(px, py, pz)
	hi := lo.Add(vec.New(w, h, portalThickness))
	c := lo.Add(hi).Scale(0.5)
	xf := scene.NewTransform(d.RotateX, d.RotateY, d.RotateZ, c)
	if d.RotateX == 0 && d.RotateY == 0 && d.RotateZ == 0 {
		xf = nil
	}
	alb := vec.New(0.05, 0.02, 0.08)
	if d.Albedo != nil {
		alb = d.Albedo.toV()
	}
	box := scene.Box{Min: lo, Max: hi}
	box.Mat = scene.MatEmit
	box.Albedo = alb
	box.NoCollision = true
	box.Shadow = scene.ShadowOff
	box.Xform = xf
	frame := scene.PortalFrame{
		ID:       d.ID,
		Center:   xf.ToWorld(c),
		Right:    xf.RotateDir(vec.New(1, 0, 0)).Normalize(),
		Up:       xf.RotateDir(vec.New(0, 1, 0)).Normalize(),
		Normal:   xf.RotateDir(vec.New(0, 0, -1)).Normalize(),
		Width:    w,
		Height:   h,
		LinkFile: file,
		LinkID:   id,
		Link:     -1,
	}
	return box, frame, nil
}

func resolvePortals(s *scene.Scene, portals []portalDTO, parentDir string) error {
	for i, d := range portals {
		box, frame, err := d.build(parentDir)
		if err != nil {
			return fmt.Errorf("portal[%d]: %w", i, err)
		}
		frame.BoxIndex = len(s.Boxes)
		s.Boxes = append(s.Boxes, box)
		s.Portals = append(s.Portals, frame)
	}
	return nil
}

// mergePortalFrames carries an include's portals into dst, placed by xf.
func mergePortalFrames(dst, sub *scene.Scene, xf *scene.Transform, boxOffset int) {
	for _, p := range sub.Portals {
		p = p.Placed(xf)
		p.BoxIndex += boxOffset
		dst.Portals = append(dst.Portals, p)
	}
}

// cellGap is the empty space left between two cells along X, far wider than
// any light's reach, so nothing in one cell lights, shades or blocks another.
const cellGap = 2000.0

// loadPortalCells loads every level the root scene's portals link to, and the
// levels those link to, as cells: each is merged into s along +X past the
// cells before it, terrain included. Then every portal is joined to the one
// its link names. A scene without [[portal]] is left untouched.
func loadPortalCells(s *scene.Scene, rootPath string, deps *[]string, follow *[]scene.TerrainFollowPlacement) error {
	if len(s.Portals) == 0 {
		return nil
	}
	root, err := filepath.Abs(rootPath)
	if err != nil {
		return err
	}
	for _, p := range s.Portals {
		if p.LinkFile != "" && p.LinkFile != root && len(s.Planes) > 0 {
			return fmt.Errorf("portal %q leads to another level, but this level has infinite planes, which would cut through it (use boxes)", p.ID)
		}
	}
	s.Cells = []scene.Cell{{Path: root, Env: s.Env, Fog: s.Fog}}
	bounds := []float64{} // cell boundaries along X, between cells
	for i := 0; i < len(s.Portals); i++ {
		file := s.Portals[i].LinkFile
		if file == "" || cellIndex(s, file) >= 0 {
			continue
		}
		if len(s.Cells) >= scene.CellMaxCount {
			return fmt.Errorf("portal %q: more than %d levels joined by portals", s.Portals[i].ID, scene.CellMaxCount)
		}
		// A cell loads with its own include seen-set, so a level that links
		// back to this one is not an include cycle.
		var cellFollow []scene.TerrainFollowPlacement
		sub, err := load(file, nil, map[string]bool{}, deps, &cellFollow)
		if err != nil {
			return fmt.Errorf("portal %q: level %q: %w", s.Portals[i].ID, file, err)
		}
		if len(sub.Planes) > 0 {
			return fmt.Errorf("portal %q: level %q has infinite planes, which a portal level cannot have (use boxes)", s.Portals[i].ID, file)
		}
		_, prevMax := extentX(s)
		subMin, _ := extentX(sub)
		dx := math.Ceil((prevMax+cellGap-subMin)/100) * 100
		offset := vec.New(dx, 0, 0)
		bounds = append(bounds, prevMax+cellGap/2)

		cellIdx := len(s.Cells)
		portalsBefore := len(s.Portals)
		terrains := sub.Terrains
		sub.Terrains = nil // merged whole below, not as pads on ours
		inc := includeDTO{File: file, At: vec3{dx, 0, 0}}
		if err := mergeLoadedInclude(s, rootPath, inc, file, -1-cellIdx, 0, sub, scene.Translation(offset), false, cellFollow, follow); err != nil {
			return fmt.Errorf("portal %q: level %q: %w", s.Portals[i].ID, file, err)
		}
		for _, t := range terrains {
			t.Translate(dx, 0)
			s.Terrains = append(s.Terrains, t)
		}
		for j := portalsBefore; j < len(s.Portals); j++ {
			s.Portals[j].Cell = cellIdx
		}
		s.Cells = append(s.Cells, scene.Cell{Path: file, Offset: offset, Env: sub.Env, Fog: sub.Fog})
	}
	// Cells are slabs along X: everything up to the first boundary is the
	// root, and so on.
	for i := range s.Cells {
		lo, hi := math.Inf(-1), math.Inf(1)
		if i > 0 {
			lo = bounds[i-1]
		}
		if i < len(bounds) {
			hi = bounds[i]
		}
		s.Cells[i].Min = vec.New(lo, math.Inf(-1), math.Inf(-1))
		s.Cells[i].Max = vec.New(hi, math.Inf(1), math.Inf(1))
	}
	if len(s.Portals) > scene.PortalMaxCount {
		return fmt.Errorf("%d portals: at most %d", len(s.Portals), scene.PortalMaxCount)
	}
	return linkPortals(s)
}

// linkPortals joins every portal to the one its link names and gives each
// opening its slot, so the renderer can tell a portal hit from a wall.
func linkPortals(s *scene.Scene) error {
	for i := range s.Portals {
		p := &s.Portals[i]
		cell := p.Cell
		if p.LinkFile != "" {
			cell = cellIndex(s, p.LinkFile)
		}
		p.Link = -1
		for j := range s.Portals {
			if s.Portals[j].Cell == cell && s.Portals[j].ID == p.LinkID && j != i {
				p.Link = j
				break
			}
		}
		if p.Link < 0 {
			where := "this level"
			if p.LinkFile != "" {
				where = p.LinkFile
			}
			return fmt.Errorf("portal %q: no portal %q in %s", p.ID, p.LinkID, where)
		}
		s.Boxes[p.BoxIndex].Portal = i + 1
	}
	for i := range s.Portals {
		p := &s.Portals[i]
		p.ToLink = scene.LinkTransform(*p, s.Portals[p.Link])
	}
	return nil
}

func cellIndex(s *scene.Scene, file string) int {
	for i, c := range s.Cells {
		if c.Path == file {
			return i
		}
	}
	return -1
}

// extentX is the X extent of everything finite in s: primitives, lights and
// terrains. Empty scenes report (0, 0).
func extentX(s *scene.Scene) (float64, float64) {
	lo, hi := math.Inf(1), math.Inf(-1)
	add := func(a, b vec.V) {
		lo = math.Min(lo, a.X)
		hi = math.Max(hi, b.X)
	}
	for i := range s.Boxes {
		add(s.Boxes[i].WorldBounds())
	}
	for i := range s.Spheres {
		add(s.Spheres[i].WorldBounds())
	}
	for i := range s.Cylinders {
		add(s.Cylinders[i].WorldBounds())
	}
	for i := range s.Cones {
		add(s.Cones[i].WorldBounds())
	}
	for i := range s.Tori {
		add(s.Tori[i].WorldBounds())
	}
	for i := range s.Rings {
		add(s.Rings[i].WorldBounds())
	}
	for i := range s.Lenses {
		add(s.Lenses[i].WorldBounds())
	}
	for _, l := range s.Lights {
		add(l.Pos, l.Pos)
	}
	for _, t := range s.Terrains {
		add(vec.New(t.OriginX, 0, 0), vec.New(t.OriginX+t.SizeX, 0, 0))
	}
	if lo > hi {
		return 0, 0
	}
	return lo, hi
}
