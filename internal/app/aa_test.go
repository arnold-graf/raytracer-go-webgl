package app

import "testing"

func TestStartupAA(t *testing.T) {
	t.Setenv("RAYTRACER_AA_SPATIAL", "")
	for env, want := range map[string]int{"": aaMetalFX, "mfx": aaMetalFX, "own": aaOwn, "off": aaOff} {
		t.Setenv("RAYTRACER_AA", env)
		if got := aaModeFromEnv(); got != want {
			t.Errorf("RAYTRACER_AA=%q starts with AA %q, want %q", env, aaLabel(got), aaLabel(want))
		}
	}
}
