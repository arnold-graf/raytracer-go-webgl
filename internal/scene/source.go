package scene

import "sync"

// SourceRef is the scene-file line a primitive was authored on. Parent links to
// the [[include]] (or [[door]]) line that placed the file this ref lives in,
// so following Parent walks from the primitive out to the top-level scene.
type SourceRef struct {
	File   string // absolute path
	Line   int    // 1-based
	Kind   string // TOML array-table name: "box", "include", "door", ...
	Parent int32  // 0 = top of the chain
}

// Source ids are interned process-wide rather than per Scene: instancing
// templates, door panels and sub-scenes copy primitives between scenes, and a
// global id stays valid through every copy. Hot reloads re-intern the same
// refs, so the table only grows when files gain lines.
var sources struct {
	sync.Mutex
	refs []SourceRef // refs[id-1]
	ids  map[SourceRef]int32
}

// InternSource returns the id for r, adding it on first use. Ids start at 1 so
// the zero Surface.Src means "unknown".
func InternSource(r SourceRef) int32 {
	sources.Lock()
	defer sources.Unlock()
	if id, ok := sources.ids[r]; ok {
		return id
	}
	if sources.ids == nil {
		sources.ids = map[SourceRef]int32{}
	}
	sources.refs = append(sources.refs, r)
	id := int32(len(sources.refs))
	sources.ids[r] = id
	return id
}

// SourceOf returns the ref for id; ok is false for 0 or an unknown id.
func SourceOf(id int32) (SourceRef, bool) {
	sources.Lock()
	defer sources.Unlock()
	if id <= 0 || int(id) > len(sources.refs) {
		return SourceRef{}, false
	}
	return sources.refs[id-1], true
}

// SourceChain returns id's ref followed by each enclosing include, innermost
// first.
func SourceChain(id int32) []SourceRef {
	var out []SourceRef
	for len(out) < 64 { // guards against a cycle, which interning cannot build
		r, ok := SourceOf(id)
		if !ok {
			break
		}
		out = append(out, r)
		id = r.Parent
	}
	return out
}

// RerootSource hangs root under the outermost frame of id's chain: the result
// is id's chain continued by root's. Merging a sub-scene through an [[include]]
// reroots each merged primitive under that include line. An unknown id (0)
// becomes root, so geometry without its own line still names its include.
func RerootSource(id, root int32) int32 {
	if root == 0 {
		return id
	}
	r, ok := SourceOf(id)
	if !ok {
		return root
	}
	r.Parent = RerootSource(r.Parent, root)
	return InternSource(r)
}

// RerootSources applies RerootSource to every primitive appended to s since
// from was counted.
func (s *Scene) RerootSources(from PrimitiveCounts, root int32) {
	if root == 0 {
		return
	}
	s.forSurfacesSince(from, func(sf *Surface) { sf.Src = RerootSource(sf.Src, root) })
}

func (s *Scene) forSurfacesSince(from PrimitiveCounts, fn func(*Surface)) {
	for i := from.Spheres; i < len(s.Spheres); i++ {
		fn(&s.Spheres[i].Surface)
	}
	for i := from.Boxes; i < len(s.Boxes); i++ {
		fn(&s.Boxes[i].Surface)
	}
	for i := from.Cylinders; i < len(s.Cylinders); i++ {
		fn(&s.Cylinders[i].Surface)
	}
	for i := from.Cones; i < len(s.Cones); i++ {
		fn(&s.Cones[i].Surface)
	}
	for i := from.Tori; i < len(s.Tori); i++ {
		fn(&s.Tori[i].Surface)
	}
	for i := from.Rings; i < len(s.Rings); i++ {
		fn(&s.Rings[i].Surface)
	}
	for i := from.Lenses; i < len(s.Lenses); i++ {
		fn(&s.Lenses[i].Surface)
	}
	for i := from.Planes; i < len(s.Planes); i++ {
		fn(&s.Planes[i].Surface)
	}
}
