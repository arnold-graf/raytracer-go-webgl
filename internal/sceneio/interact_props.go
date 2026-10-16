package sceneio

import "raytracer/internal/scene"

type interactPropsDTO struct {
	Hint  string  `toml:"hint"`
	OnUse string  `toml:"on_use"`
	Range float64 `toml:"use_range"`
}

func (p interactPropsDTO) build() scene.Interactable {
	return scene.InteractFromOnUse(p.Hint, p.OnUse, p.Range)
}

// register makes the primitive ref, just appended to s, a use target when it
// has an on_use. Boxes, spheres and lights have maps of their own.
func (p interactPropsDTO) register(s *scene.Scene, ref scene.PrimRef) {
	if p.OnUse == "" {
		return
	}
	s.SetPrimInteract(ref, s.RegisterInteractable(p.build()))
}
