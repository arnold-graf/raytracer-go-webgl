package sceneio

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

const maxInstances = 32768

// expandInstancedInclude registers BLAS templates and TLAS placements for an
// [[include]] with instance = true. Layout files (only nested includes) expand
// recursively; leaf files become shared templates.
func expandInstancedInclude(dst *scene.Scene, inc includeDTO, parentDir string, parentXf *scene.Transform, frame int32, seen map[string]bool, deps *[]string, followPlacements *[]scene.TerrainFollowPlacement) error {
	incPath := inc.File
	if !filepath.IsAbs(incPath) {
		incPath = filepath.Join(parentDir, incPath)
	}
	dto, _, _, err := decodeSceneFile(incPath, inc.Props)
	if err != nil {
		return err
	}

	// Terrain pads/features from layout files still merge into the parent.
	if err := mergeTerrainFromDTO(dst, dto, parentXf); err != nil {
		return err
	}

	for i, child := range dto.Include {
		childPath := child.File
		if !filepath.IsAbs(childPath) {
			childPath = filepath.Join(filepath.Dir(incPath), childPath)
		}
		childFollow := child.FollowTerrain
		childSub, err := load(childPath, child.Props, seen, deps, nil)
		if err != nil {
			return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
		}
		childXf, err := instanceTransformFromDTO(dst, child, childFollow, childSub)
		if err != nil {
			return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
		}
		childXf = parentXf.Compose(childXf)
		childFrame := scene.RerootSource(dto.src.id("include", i), frame)
		childDTO, _, _, err := decodeSceneFile(childPath, child.Props)
		if err != nil {
			return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
		}
		if isLayoutDTO(childDTO) {
			if err := expandInstancedInclude(dst, child, filepath.Dir(incPath), childXf, childFrame, seen, deps, followPlacements); err != nil {
				return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
			}
			continue
		}
		if isDynamicInclude(child, childSub) {
			if childFollow {
				return fmt.Errorf("include instance child[%d] %q: a pickup or physics body cannot follow terrain inside an instanced layout", i, child.File)
			}
			d := scene.DeferredInclude{
				Spec: &deferredSpec{inc: child, incPath: childPath, parentPath: incPath, index: i, sub: childSub},
				Xf:   childXf,
				Src:  childFrame,
			}
			if err := placeDeferred(dst, d, seen); err != nil {
				return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
			}
			continue
		}
		if err := registerInstancePlacement(dst, childPath, child.Props, childXf, childFollow, child.At.toV().Y, childFrame, seen, deps); err != nil {
			return fmt.Errorf("include instance child[%d] %q: %w", i, child.File, err)
		}
	}
	return nil
}

// registerLeafInstance registers a single template file as one TLAS placement.
func registerLeafInstance(dst *scene.Scene, inc includeDTO, parentDir string, frame int32, seen map[string]bool, deps *[]string) error {
	incPath := inc.File
	if !filepath.IsAbs(incPath) {
		incPath = filepath.Join(parentDir, incPath)
	}
	dto, _, _, err := decodeSceneFile(incPath, inc.Props)
	if err != nil {
		return err
	}
	follow := inc.FollowTerrain
	if isLayoutDTO(dto) {
		sub, err := load(incPath, inc.Props, seen, deps, nil)
		if err != nil {
			return err
		}
		parentXf, err := instanceTransformForInclude(dst, inc, follow, sub)
		if err != nil {
			return err
		}
		return expandInstancedInclude(dst, inc, parentDir, parentXf, frame, seen, deps, nil)
	}
	sub, err := dto.build()
	if err != nil {
		return err
	}
	xf, err := instanceTransformForInclude(dst, inc, follow, sub)
	if err != nil {
		return err
	}
	if err := mergeTerrainFromDTO(dst, dto, xf); err != nil {
		return err
	}
	return registerInstancePlacement(dst, incPath, inc.Props, xf, follow, inc.At.toV().Y, frame, seen, deps)
}

func registerInstancePlacement(dst *scene.Scene, absPath string, params map[string]any, xf *scene.Transform, follow bool, yOffset float64, frame int32, seen map[string]bool, deps *[]string) error {
	cat := dst.Instancing()
	if cat == nil {
		return fmt.Errorf("instancing catalog unavailable")
	}
	if len(cat.Placements) >= maxInstances {
		return fmt.Errorf("instance limit %d exceeded", maxInstances)
	}
	key := templateKey(absPath, params)
	tid, err := ensureTemplate(cat, key, absPath, params, seen, deps)
	if err != nil {
		return err
	}
	cat.Placements = append(cat.Placements, scene.InstancePlacement{
		TemplateIndex: tid,
		Xform:         xf,
		YOffset:       yOffset,
		FollowTerrain: follow,
		Src:           frame,
	})
	// The template's pickups and physics bodies, at this placement.
	for _, d := range cat.Templates[tid].Deferred {
		if follow {
			return fmt.Errorf("%q: a template with pickups or physics bodies cannot follow terrain", absPath)
		}
		d.Xf = composeXf(xf, d.Xf)
		d.Src = scene.RerootSource(d.Src, frame)
		if err := placeDeferred(dst, d, seen); err != nil {
			return err
		}
	}
	return nil
}

func ensureTemplate(cat *scene.InstancingCatalog, key, absPath string, params map[string]any, seen map[string]bool, deps *[]string) (int, error) {
	for i, t := range cat.Templates {
		if t.Key == key {
			return i, nil
		}
	}
	tmpl, err := loadTemplateScene(absPath, params, seen, deps)
	if err != nil {
		return 0, err
	}
	deferred := tmpl.Deferred
	tmpl.Deferred = nil
	cat.Templates = append(cat.Templates, scene.InstanceTemplate{
		Key:      key,
		Source:   absPath,
		Params:   params,
		Scene:    tmpl,
		Deferred: deferred,
	})
	return len(cat.Templates) - 1, nil
}

// templateMark is a key in the loader's seen map, set while a template's file
// tree loads: the map already reaches every nested load, and no file path can
// collide with it. Under it, includes that carry physics or an interactable
// are deferred (scene.DeferredInclude) rather than merged.
const templateMark = "\x00template"

func inTemplate(seen map[string]bool) bool { return seen[templateMark] }

func loadTemplateScene(path string, params map[string]any, seen map[string]bool, deps *[]string) (*scene.Scene, error) {
	// Templates are leaf assets: load without propagating follow_terrain and
	// without merging nested includes into the parent (pine-tree has none).
	if !inTemplate(seen) {
		seen[templateMark] = true
		defer delete(seen, templateMark)
	}
	s, err := load(path, params, seen, deps, nil)
	if err != nil {
		return nil, err
	}
	// Anything dynamic still here came from the file itself rather than an
	// include, and would be frozen into every placement without a word.
	if len(s.DynamicBodies) > 0 {
		return nil, fmt.Errorf("instanced template %q has a physics body of its own (%q); move it into an [[include]] or drop instance = true", path, s.DynamicBodies[0].Name)
	}
	for _, ia := range s.Interactables {
		if ia.Handler == "pickup" {
			return nil, fmt.Errorf("instanced template %q has a pickup of its own; move it into an [[include]] or drop instance = true", path)
		}
	}
	return s, nil
}

// deferredSpec is scene.DeferredInclude.Spec: the include as its parent file
// wrote it, and the object it loaded once for every placement.
type deferredSpec struct {
	inc        includeDTO
	incPath    string
	parentPath string
	index      int
	sub        *scene.Scene
}

// isDynamicInclude reports whether an include makes a physics body or an
// interactable: what a shared template cannot hold. Decided as
// mergeIncludePhysics resolves the mode.
func isDynamicInclude(inc includeDTO, sub *scene.Scene) bool {
	if inc.Interact != "" {
		return true
	}
	spec, err := physicsFromDTO(mergePhysicsDTO(subFilePhysics(sub), inc.Physics))
	return err == nil && spec.Mode != "" && spec.Mode != scene.PhysicsStatic
}

// placeDeferred puts a dynamic include into dst at xf, as the include line
// src: while a template loads, onto dst's own deferred list for its
// placements to take; otherwise merged as real primitives.
func placeDeferred(dst *scene.Scene, d scene.DeferredInclude, seen map[string]bool) error {
	if inTemplate(seen) {
		dst.Deferred = append(dst.Deferred, d)
		return nil
	}
	sp := d.Spec.(*deferredSpec)
	return mergeLoadedInclude(dst, sp.parentPath, sp.inc, sp.incPath, sp.index, d.Src, sp.sub, d.Xf, false, nil, nil)
}

// composeXf is a.Compose(b) where either may be nil (identity).
func composeXf(a, b *scene.Transform) *scene.Transform {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return a.Compose(b)
}

func templateKey(absPath string, params map[string]any) string {
	if len(params) == 0 {
		return absPath
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	h.Write([]byte(absPath))
	for _, k := range keys {
		h.Write([]byte(k))
		fmt.Fprintf(h, "=%v;", params[k])
	}
	return absPath + "|" + hex.EncodeToString(h.Sum(nil))[:16]
}

func isLayoutDTO(dto sceneDTO) bool {
	if len(dto.Include) == 0 {
		return false
	}
	return !dto.hasDirectGeometry()
}

func (dto sceneDTO) hasDirectGeometry() bool {
	return len(dto.Sphere) > 0 || len(dto.Plane) > 0 || len(dto.Box) > 0 ||
		len(dto.Cylinder) > 0 || len(dto.RoundedCone) > 0 || len(dto.Cone) > 0 || len(dto.Torus) > 0 || len(dto.Ring) > 0 ||
		len(dto.Lens) > 0
}

func instanceTransformFromDTO(dst *scene.Scene, inc includeDTO, follow bool, sub *scene.Scene) (*scene.Transform, error) {
	at := inc.At.toV()
	if !follow {
		if h, ok := dst.TerrainHeightAt(at.X, at.Z); ok {
			at.Y = h + at.Y
		}
	}
	return buildIncludeTransform(inc, at, sub)
}

func mergeTerrainFromDTO(dst *scene.Scene, dto sceneDTO, xf *scene.Transform) error {
	s, err := dto.build()
	if err != nil {
		return err
	}
	mergeTerrainFromScene(dst, s, xf)
	return nil
}

func mergeTerrainFromScene(dst, sub *scene.Scene, xf *scene.Transform) {
	var pads []scene.TerrainPad
	var features []scene.TerrainFeature
	var zones []scene.TerrainZone
	for i := range sub.Terrains {
		yaw := xf.YawRad()
		for _, p := range sub.Terrains[i].Pads {
			if xf != nil {
				c := xf.ToWorld(vec.New(p.CenterX, 0, p.CenterZ))
				p.CenterX, p.CenterZ = c.X, c.Z
				p.Angle += yaw
			}
			pads = append(pads, p)
		}
		for _, f := range sub.Terrains[i].Features {
			if xf != nil {
				w := xf.ToWorld(vec.New(f.PosX, 0, f.PosZ))
				f.PosX, f.PosZ = w.X, w.Z
				f.Angle += yaw
			}
			features = append(features, f)
		}
		for _, z := range sub.Terrains[i].Zones {
			if xf != nil {
				for j := range z.Vertices {
					w := xf.ToWorld(vec.New(z.Vertices[j].X, 0, z.Vertices[j].Z))
					z.Vertices[j].X, z.Vertices[j].Z = w.X, w.Z
				}
				z.Angle += yaw
			}
			zones = append(zones, z)
		}
	}
	addTerrainPads(dst, pads)
	addTerrainFeatures(dst, features)
	addTerrainZones(dst, zones)
}

// mergeInstancingCatalog appends sub's instancing templates/placements into dst,
// composing each placement with the include transform xf.
func mergeInstancingCatalog(dst, sub *scene.Scene, xf *scene.Transform, frame int32) {
	subCat := sub.Instancing()
	if subCat == nil || len(subCat.Placements) == 0 {
		return
	}
	dstCat := dst.Instancing()
	templateMap := make(map[int]int, len(subCat.Templates))
	for i, tmpl := range subCat.Templates {
		tid := -1
		for j, existing := range dstCat.Templates {
			if existing.Key == tmpl.Key {
				tid = j
				break
			}
		}
		if tid < 0 {
			dstCat.Templates = append(dstCat.Templates, tmpl)
			tid = len(dstCat.Templates) - 1
		}
		templateMap[i] = tid
	}
	for _, pl := range subCat.Placements {
		xfPl := pl.Xform
		if xf != nil {
			xfPl = xf.Compose(pl.Xform)
		}
		dstCat.Placements = append(dstCat.Placements, scene.InstancePlacement{
			TemplateIndex: templateMap[pl.TemplateIndex],
			Xform:         xfPl,
			YOffset:       pl.YOffset,
			FollowTerrain: pl.FollowTerrain,
			Src:           scene.RerootSource(pl.Src, frame),
		})
	}
}
