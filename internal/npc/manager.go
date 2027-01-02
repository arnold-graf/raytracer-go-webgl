package npc

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/bbitechnologies/jolt-go/jolt"

	"raytracer/internal/character"
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// Manager owns runtime NPC agents and writes their poses into the scene.
type Manager struct {
	agents []Agent
	rigs   map[string]*character.Rig
	// nextGroup hands out the unique Jolt collision group per ragdoll.
	nextGroup uint32
	// watch is what the NPCs look at when they notice it: the player's eye.
	watch *vec.V
}

// Agent is one instantiated character in the world.
type Agent struct {
	Name   string
	Rig    *character.Rig
	Spawn  vec.V
	Body   character.SpawnedBody
	Driver *character.Driver
	Nav    *Navigator
	// Ragdoll is set while the agent is simulated in a Jolt world; without
	// one the clip pose is rendered directly.
	Ragdoll *character.Ragdoll
	poses   []vec.Pose
	gaze    *gaze // set when the agent has a look, and so eyes
}

// NewManager returns an empty NPC manager.
func NewManager() *Manager {
	return &Manager{rigs: map[string]*character.Rig{}}
}

// Instantiate spawns all NPCs declared in sc.NPCSpawns on the world surface,
// applies their initial pose, and calls sc.Touch() once.
func (m *Manager) Instantiate(sc *scene.Scene, world character.FootWorld) error {
	if sc == nil || len(sc.NPCSpawns) == 0 {
		return nil
	}
	m.Destroy()
	// Everyone is placed before anyone's primitives are added: probing the
	// ground indexes the scene, and adding to it starts that over.
	for i, sp := range sc.NPCSpawns {
		rig, err := m.loadRig(sp.Rig)
		if err != nil {
			return fmt.Errorf("npc[%d]: %w", i, err)
		}
		sp.Pos = onTerrain(sc, sp.Pos)
		name := fmt.Sprintf("npc_%d", i)
		heading := sp.Heading
		if heading == 0 && sp.Yaw != 0 {
			heading = sp.Yaw
		}
		nav := NewNavigator(sp)
		if nav != nil {
			if len(sp.Patrol) > 0 {
				for len(sp.Patrol) > 1 && nav.atTarget(sp.Pos, heading, rig.Navigation) {
					next := (nav.wpIdx + 1) % len(sp.Patrol)
					if next == nav.wpIdx {
						break
					}
					nav.wpIdx = next
				}
			}
			heading = nav.InitialHeading(sp.Pos)
		}
		speed := sp.Speed
		if nav != nil && speed < 0.05 {
			speed = nav.walkSpeed
		}
		a := Agent{
			Name:   name,
			Rig:    rig,
			Spawn:  sp.Pos,
			Nav:    nav,
			Driver: character.NewDriver(rig, sp.Pos, heading, speed, world),
		}
		m.agents = append(m.agents, a)
	}
	for i := range m.agents {
		if err := m.agents[i].addBody(sc, sc.NPCSpawns[i].Look, i); err != nil {
			return fmt.Errorf("npc[%d]: %w", i, err)
		}
	}
	sc.Touch()
	return nil
}

// onTerrain lifts a spawn without a height (Y = 0) onto the terrain over it: the
// ground is looked for no higher than the character's head.
func onTerrain(sc *scene.Scene, p vec.V) vec.V {
	if p.Y != 0 {
		return p
	}
	if h, ok := sc.TerrainHeightAt(p.X, p.Z); ok && h > 0 {
		p.Y = h
	}
	return p
}

// addBody adds the agent's primitives to sc: its look's, or without one the
// rig's own shapes.
func (a *Agent) addBody(sc *scene.Scene, look *scene.Scene, seed int) (err error) {
	if look == nil {
		a.Body = character.SpawnAttachments(a.Rig, sc)
	} else {
		if a.Body, err = character.SpawnLook(a.Rig, look, sc); err != nil {
			return err
		}
		a.gaze = newGaze(seed)
	}
	sc.DynamicBodies = append(sc.DynamicBodies, scene.DynamicBody{
		Name:      a.Name,
		Boxes:     a.Body.Boxes,
		Cylinders: a.Body.Cylinders,
		Spheres:   a.Body.Spheres,
		Tori:      a.Body.Tori,
	})
	a.show(sc, a.Driver.World)
	return nil
}

// AttachPhysics gives every agent a ragdoll in ps (replacing any previous
// ones). Call DetachPhysics before ps is destroyed.
func (m *Manager) AttachPhysics(ps *jolt.PhysicsSystem) error {
	m.DetachPhysics()
	if ps == nil {
		return nil
	}
	for i := range m.agents {
		a := &m.agents[i]
		m.nextGroup++
		rd, err := character.NewRagdoll(a.Driver, ps, m.nextGroup)
		if err != nil {
			m.DetachPhysics()
			return fmt.Errorf("%s: %w", a.Name, err)
		}
		a.Ragdoll = rd
	}
	return nil
}

// DetachPhysics removes all ragdolls from their world; agents fall back to
// rendering the clip pose.
func (m *Manager) DetachPhysics() {
	if m == nil {
		return
	}
	for i := range m.agents {
		m.agents[i].Ragdoll.Destroy()
		m.agents[i].Ragdoll = nil
	}
}

// Destroy frees ragdolls and Jolt poses. The manager is empty afterwards.
func (m *Manager) Destroy() {
	if m == nil {
		return
	}
	m.DetachPhysics()
	for i := range m.agents {
		m.agents[i].Driver.Destroy()
	}
	m.agents = m.agents[:0]
}

// Update advances navigation and animation by dt seconds (wall-clock; the
// same step the Jolt world takes) and writes poses into the scene. With
// ragdolls attached it shows the bodies of the last physics step and aims
// the next one at the new clip pose. Returns true if any pose changed.
func (m *Manager) Update(sc *scene.Scene, world character.FootWorld, dt float64) bool {
	if sc == nil || len(m.agents) == 0 {
		return false
	}
	peers := make([]*Agent, len(m.agents))
	for i := range m.agents {
		peers[i] = &m.agents[i]
	}
	for i := range m.agents {
		a := &m.agents[i]
		if a.Nav != nil {
			a.Nav.Tick(a, sc, peers, dt)
		}
		a.gaze.turnHead(a, sc, m.watch, dt)
		a.Driver.Update(dt, world)
	}
	if len(m.agents) > 1 {
		m.resolveSeparation()
	}
	for i := range m.agents {
		a := &m.agents[i]
		if a.Ragdoll != nil {
			a.poses = a.Ragdoll.Poses(a.poses)
			a.gaze.aimEyes(a, a.poses, dt)
			a.show(sc, a.poses)
			if dt > 0 {
				a.Ragdoll.Drive(a.Driver, dt)
			}
		} else {
			a.gaze.aimEyes(a, a.Driver.World, dt)
			a.show(sc, a.Driver.World)
		}
	}
	sc.TouchTransforms()
	return true
}

// LookAt tells the NPCs where the player's eyes are; those who notice look
// back.
func (m *Manager) LookAt(eye vec.V) { m.watch = &eye }

// show draws the agent in the given joint poses.
func (a *Agent) show(sc *scene.Scene, joints []vec.Pose) {
	if a.gaze == nil {
		character.ApplyPose(sc, a.Body, joints)
		return
	}
	character.ApplyLook(sc, &a.Body, a.Rig, joints, a.gaze.face)
}

// JointPoses returns the poses currently shown for agent i (simulated when a
// ragdoll is attached, otherwise the clip pose).
func (m *Manager) JointPoses(i int) []vec.Pose {
	a := &m.agents[i]
	if a.Ragdoll != nil && len(a.poses) > 0 {
		return a.poses
	}
	return a.Driver.World
}

// Agents returns the live agents.
func (m *Manager) Agents() []Agent { return m.agents }

func (m *Manager) loadRig(path string) (*character.Rig, error) {
	root, err := moduleRoot()
	if err != nil {
		return nil, err
	}
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(root, path)
	}
	if r, ok := m.rigs[abs]; ok {
		return r, nil
	}
	r, err := loadRigCached(abs, root)
	if err != nil {
		return nil, err
	}
	m.rigs[abs] = r
	return r, nil
}

func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("go.mod not found from %s", dir)
		}
		dir = parent
	}
}
