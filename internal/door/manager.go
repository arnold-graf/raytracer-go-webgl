package door

import (
	"fmt"
	"math"

	"raytracer/internal/scene"
	"raytracer/internal/util"
	"raytracer/internal/vec"
)

// Manager owns runtime door agents and writes panel transforms into the scene.
type Manager struct {
	agents    []Agent
	onAnimate AnimateHook
}

// SetAnimateHook registers a callback for door open/close sounds. Optional.
func (m *Manager) SetAnimateHook(h AnimateHook) {
	if m == nil {
		return
	}
	m.onAnimate = h
}

// NewManager returns an empty door manager.
func NewManager() *Manager {
	return &Manager{}
}

func snapshotClosedBase(xf *scene.Transform, axis vec.V, closedOffset float64, hinge vec.V) *scene.Transform {
	var base *scene.Transform
	if xf != nil {
		cpy := *xf
		base = &cpy
	}
	if closedOffset != 0 {
		deg := closedOffset * 180 / math.Pi
		off := scene.RotationAbout(axis, deg, hinge)
		base = off.Compose(base)
	}
	return base
}

func snapshotPanelXforms(sc *scene.Scene, geom scene.DoorPanelGeom, axis vec.V, closedOffset float64, hinge vec.V) panelXforms {
	out := panelXforms{
		boxes:     map[int]*scene.Transform{},
		spheres:   map[int]*scene.Transform{},
		cylinders: map[int]*scene.Transform{},
	}
	for i := geom.Boxes[0]; i < geom.Boxes[1]; i++ {
		out.boxes[i] = snapshotClosedBase(sc.Boxes[i].Xform, axis, closedOffset, hinge)
	}
	for i := geom.Spheres[0]; i < geom.Spheres[1]; i++ {
		out.spheres[i] = snapshotClosedBase(sc.Spheres[i].Xform, axis, closedOffset, hinge)
	}
	for i := geom.Cylinders[0]; i < geom.Cylinders[1]; i++ {
		out.cylinders[i] = snapshotClosedBase(sc.Cylinders[i].Xform, axis, closedOffset, hinge)
	}
	return out
}

// uniqueIDs renames repeated door ids (an object included several times) to
// id#2, id#3 and so on, in scene order. Bodies, colliders and collision state
// are all found by id, so copies sharing one would share the first's collider.
func uniqueIDs(sc *scene.Scene) {
	seen := make(map[string]int, len(sc.DoorSpecs))
	for i := range sc.DoorSpecs {
		spec := &sc.DoorSpecs[i]
		seen[spec.ID]++
		if n := seen[spec.ID]; n > 1 {
			spec.ID = fmt.Sprintf("%s#%d", spec.ID, n)
			if spec.Interact != nil {
				ia := *spec.Interact
				ia.DoorID = spec.ID
				spec.Interact = &ia
			}
		}
	}
}

// Instantiate spawns doors from scene DoorSpecs, registers panel DynamicBodies,
// and snapshots each panel's closed transform.
func (m *Manager) Instantiate(sc *scene.Scene) error {
	if sc == nil {
		return nil
	}
	m.agents = m.agents[:0]
	uniqueIDs(sc)
	for i, spec := range sc.DoorSpecs {
		a := newAgent(spec)
		if a == nil {
			return fmt.Errorf("door[%d] %q: invalid spec", i, spec.ID)
		}
		for j := range a.Panels {
			p := &a.Panels[j]
			if p.Geom.PrimaryBox() < 0 || p.Geom.PrimaryBox() >= len(sc.Boxes) {
				return fmt.Errorf("door[%d] %q: panel[%d] has no valid box", i, spec.ID, j)
			}
			var closedOffset float64
			if j < len(spec.PanelClosedAngles) {
				closedOffset = spec.PanelClosedAngles[j]
			}
			axis := a.HingeDir
			hinge := p.Hinge
			if a.isSliding() {
				hinge = vec.V{}
			}
			p.closed = snapshotPanelXforms(sc, p.Geom, axis, closedOffset, hinge)
		}
		sc.DynamicBodies = append(sc.DynamicBodies, doorDynamicBody(a))
		if spec.Interact != nil {
			iaIdx := sc.RegisterInteractable(*spec.Interact)
			for j := range a.Panels {
				for bi := a.Panels[j].Geom.Boxes[0]; bi < a.Panels[j].Geom.Boxes[1]; bi++ {
					sc.SetBoxInteract(bi, iaIdx)
				}
			}
			a.Interact = &sc.Interactables[iaIdx]
		}
		m.agents = append(m.agents, *a)
		m.agents[len(m.agents)-1].SoundCenter = panelWorldCenter(sc, a.Panels[0].Geom)
	}
	if len(m.agents) > 0 {
		m.applyAll(sc)
		m.gatherSweeps(sc)
		sc.Touch()
	}
	return nil
}

func doorDynamicBody(a *Agent) scene.DynamicBody {
	body := scene.DynamicBody{Name: "door_" + a.ID}
	body.Boxes = unionRange(panelRanges(a, func(p Panel) [2]int { return p.Geom.Boxes }))
	body.Spheres = unionRange(panelRanges(a, func(p Panel) [2]int { return p.Geom.Spheres }))
	body.Cylinders = unionRange(panelRanges(a, func(p Panel) [2]int { return p.Geom.Cylinders }))
	return body
}

func panelRanges(a *Agent, pick func(Panel) [2]int) [][2]int {
	out := make([][2]int, len(a.Panels))
	for i, p := range a.Panels {
		out[i] = pick(p)
	}
	return out
}

func unionRange(ranges [][2]int) [2]int {
	min, max := -1, -1
	for _, r := range ranges {
		if r[0] >= r[1] {
			continue
		}
		if min < 0 || r[0] < min {
			min = r[0]
		}
		if r[1]-1 > max {
			max = r[1] - 1
		}
	}
	if min < 0 {
		return [2]int{0, 0}
	}
	return [2]int{min, max + 1}
}

// PanelBlocks reports whether the door's panels should block movement (not ghosting).
func (m *Manager) PanelBlocks(id string) bool {
	for i := range m.agents {
		if m.agents[i].ID == id {
			return m.agents[i].PanelCollision
		}
	}
	return true
}

func (m *Manager) GhostBox(boxIndex int) bool {
	for i := range m.agents {
		a := &m.agents[i]
		if !a.PanelCollision {
			for _, idx := range a.boxIndices() {
				if idx == boxIndex {
					return true
				}
			}
		}
	}
	return false
}

// CanUseInteract reports whether the player can use this door interactable now.
func (m *Manager) CanUseInteract(ia *scene.Interactable, playerPos vec.V) bool {
	a := m.agentForInteract(ia, playerPos)
	if a == nil {
		return true
	}
	return a.isInteractable()
}

// BoltedAgainst reports whether this interactable is a door bolted from the
// side the player is not on.
func (m *Manager) BoltedAgainst(ia *scene.Interactable, playerPos vec.V) bool {
	a := m.agentForInteract(ia, playerPos)
	return a != nil && a.boltedAgainst(playerPos)
}

func (m *Manager) agentForInteract(ia *scene.Interactable, playerPos vec.V) *Agent {
	if ia == nil {
		return nil
	}
	if ia.BoxIndex >= 0 {
		for i := range m.agents {
			a := &m.agents[i]
			for _, p := range a.Panels {
				for bi := p.Geom.Boxes[0]; bi < p.Geom.Boxes[1]; bi++ {
					if bi == ia.BoxIndex {
						return a
					}
				}
			}
		}
	}
	if ia.DoorID != "" {
		for i := range m.agents {
			if m.agents[i].ID == ia.DoorID {
				return &m.agents[i]
			}
		}
	}
	return nil
}

// ToggleInteract opens or closes the door matching the activated interactable.
// Needed when the same door id appears multiple times (repeated [[include]]).
func (m *Manager) ToggleInteract(ia *scene.Interactable, playerPos vec.V) bool {
	if ia == nil {
		return false
	}
	best := m.agentForInteract(ia, playerPos)
	if best == nil {
		if ia.DoorID != "" {
			return m.Toggle(nil, ia.DoorID, playerPos)
		}
		return m.ToggleNearest(nil, playerPos)
	}
	m.agentToggle(best, playerPos)
	return true
}

func (m *Manager) agentToggle(a *Agent, playerPos vec.V) {
	if a == nil {
		return
	}
	before := a.State
	a.toggle(playerPos)
	m.afterToggle(a, before)
}

func (m *Manager) afterToggle(a *Agent, before string) {
	switch a.State {
	case stateOpening:
		if before != stateOpening {
			m.fireAnimate(a, true)
		}
	case stateClosing:
		if before != stateClosing {
			m.fireAnimate(a, false)
		}
	}
}

func (m *Manager) fireAnimate(a *Agent, opening bool) {
	if m == nil || m.onAnimate == nil || a == nil {
		return
	}
	travel := a.panelMaxTravel() / a.Speed
	if travel <= 0 {
		travel = 1
	}
	m.onAnimate(AnimateEvent{
		ID:         a.ID,
		Kind:       a.Kind,
		Opening:    opening,
		Center:     a.SoundCenter,
		TravelTime: travel,
	})
}

// Toggle opens or closes the door with the given id.
func (m *Manager) Toggle(sc *scene.Scene, id string, playerPos vec.V) bool {
	for i := range m.agents {
		if m.agents[i].ID == id {
			m.agentToggle(&m.agents[i], playerPos)
			return true
		}
	}
	return false
}

// ToggleNearest toggles the door whose panel is closest to pos (fallback when no ray hit).
func (m *Manager) ToggleNearest(sc *scene.Scene, pos vec.V) bool {
	var best *Agent
	bestD2 := math.Inf(1)
	for i := range m.agents {
		a := &m.agents[i]
		if len(a.Panels) == 0 {
			continue
		}
		center := panelWorldCenter(sc, a.Panels[0].Geom)
		r := 2.0
		if a.Interact != nil && a.Interact.Range > 0 {
			r = a.Interact.Range
		}
		dx := pos.X - center.X
		dy := pos.Y - center.Y
		dz := pos.Z - center.Z
		d2 := dx*dx + dy*dy + dz*dz
		if d2 <= r*r && d2 < bestD2 {
			best = a
			bestD2 = d2
		}
	}
	if best == nil {
		return false
	}
	m.agentToggle(best, pos)
	return true
}

func panelWorldCenter(sc *scene.Scene, g scene.DoorPanelGeom) vec.V {
	idx := g.PrimaryBox()
	if sc == nil || idx < 0 || idx >= len(sc.Boxes) {
		return vec.V{}
	}
	b := &sc.Boxes[idx]
	local := vec.New(
		(b.Min.X+b.Max.X)/2,
		(b.Min.Y+b.Max.Y)/2,
		(b.Min.Z+b.Max.Z)/2,
	)
	if b.Xform != nil {
		return b.Xform.ToWorld(local)
	}
	return local
}

// Update advances door animation and updates panel collision flags.
func (m *Manager) Update(sc *scene.Scene, playerPos vec.V, feetY, headY float64, dt float64) bool {
	if sc == nil || len(m.agents) == 0 {
		return false
	}
	changed := false
	skip := m.skipBoxFunc()
	for i := range m.agents {
		if m.stepAgent(sc, &m.agents[i], playerPos, feetY, headY, dt, skip) {
			changed = true
		}
	}
	if changed {
		sc.TouchTransforms()
	}
	return changed
}

func (a *Agent) frameBoxIndices() []int {
	return rangeIndices(a.FrameBoxes)
}

// skipBoxFunc tells the doors' own boxes from the scene's. Only a moving leaf
// asks, so the set is gathered on the first question.
func (m *Manager) skipBoxFunc() func(int) bool {
	var doorBoxes map[int]bool
	return func(i int) bool {
		if doorBoxes == nil {
			doorBoxes = map[int]bool{}
			for i := range m.agents {
				for _, idx := range m.agents[i].boxIndices() {
					doorBoxes[idx] = true
				}
				for _, idx := range m.agents[i].frameBoxIndices() {
					doorBoxes[idx] = true
				}
			}
		}
		return doorBoxes[i]
	}
}

func (m *Manager) stepAgent(sc *scene.Scene, a *Agent, playerPos vec.V, feetY, headY float64, dt float64, skip func(int) bool) bool {
	changed := false
	if a.isAnimating() {
		step := a.Speed * dt
		for pi := range a.Panels {
			p := &a.Panels[pi]
			proposed := util.StepToward(p.Angle, p.Target, step)
			if !a.isSliding() && proposed != p.Angle && proposed != p.Target {
				if clamped := clampAngle(sc, a, p, proposed, skip); clamped != proposed {
					// Static geometry stopped the leaf, and it will not move out
					// of the way: settle here. Otherwise the door stays
					// "opening" forever, re-probing the scene and touching its
					// transforms every frame (the scene re-uploads each time).
					proposed = clamped
					p.Target = clamped
				}
			}
			if math.Abs(proposed-p.Angle) > 1e-9 {
				p.Angle = proposed
			}
			applyPanelXform(sc, a, p, p.Angle)
			changed = true
		}
		allDone := true
		for _, p := range a.Panels {
			if !util.AtTarget(p.Angle, p.Target, 1e-4) {
				allDone = false
				break
			}
		}
		if allDone {
			if a.State == stateOpening {
				a.State = stateOpen
				a.OpenElapsed = 0
			} else if a.State == stateClosing {
				a.State = stateClosed
				a.OpenElapsed = 0
			}
		}
	} else if a.State == stateOpen && a.AutocloseTimeout > 0 {
		a.OpenElapsed += dt
		if a.OpenElapsed >= a.AutocloseTimeout {
			a.beginClose()
			m.fireAnimate(a, false)
			changed = true
		}
	}
	m.updateCollision(a, sc, playerPos, feetY, headY)
	return changed
}

func (m *Manager) updateCollision(a *Agent, sc *scene.Scene, playerPos vec.V, feetY, headY float64) {
	if a.isAnimating() {
		a.PanelCollision = false
		return
	}
	for _, p := range a.Panels {
		if PlayerOverlapsPanel(sc, p, feetY, headY, playerPos) {
			a.PanelCollision = false
			return
		}
	}
	a.PanelCollision = true
}

func (m *Manager) applyAll(sc *scene.Scene) {
	for i := range m.agents {
		for j := range m.agents[i].Panels {
			applyPanelXform(sc, &m.agents[i], &m.agents[i].Panels[j], m.agents[i].Panels[j].Angle)
		}
	}
}

// SetOpen drives the door with the given id open or closed, whatever its
// CanClose says: it is how state moves doors the player cannot use. It
// reports whether the door started to move.
func (m *Manager) SetOpen(id string, open bool, playerPos vec.V) bool {
	for i := range m.agents {
		a := &m.agents[i]
		if a.ID != id {
			continue
		}
		before := a.State
		switch {
		case open && (a.State == stateClosed || a.State == stateClosing):
			a.toggle(playerPos)
		case !open && (a.State == stateOpen || a.State == stateOpening):
			a.beginClose()
		default:
			return false
		}
		m.afterToggle(a, before)
		return true
	}
	return false
}

// SyncState opens or closes every door that follows a state key (OpenWhen)
// to match it. lookup reports a key's truth and whether the key exists; a
// door whose key does not exist is left alone. It reports whether any door
// started to move.
func (m *Manager) SyncState(lookup func(key string) (bool, bool), playerPos vec.V) bool {
	if m == nil || lookup == nil {
		return false
	}
	moved := false
	for i := range m.agents {
		key := m.agents[i].OpenWhen
		if key == "" {
			continue
		}
		v, ok := lookup(key)
		if !ok {
			continue
		}
		if m.SetOpen(m.agents[i].ID, v, playerPos) {
			moved = true
		}
	}
	return moved
}
