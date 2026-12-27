package door

import (
	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// OpenAll runs the scene's doors as the app does and steps every one to rest
// fully open (or against whatever stops it), so headless tools can render and
// time a scene with its doors open. Both-way doors open as seen from far
// below the scene.
func OpenAll(sc *scene.Scene) error {
	m := NewManager()
	if err := m.Instantiate(sc); err != nil {
		return err
	}
	far := vec.New(0, -1e6, 0)
	// Agents, not DoorSpecs: one object included several times carries the same
	// id, and toggling by id would open the first include repeatedly and leave
	// the rest shut.
	for i := range m.agents {
		m.agents[i].Bolt = 0
		m.agentToggle(&m.agents[i], far)
	}
	for i := 0; i < 600; i++ {
		m.Update(sc, far, far.Y, far.Y, 1.0/60.0)
	}
	return nil
}
