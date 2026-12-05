package scenestate

import (
	"os"
	"path/filepath"
	"testing"

	"raytracer/internal/sceneio"
)

// Truthy finds a key by its local name in whichever file declares it, and
// follows a state action.
func TestTruthyFollowsStateAction(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "lever.toml"), []byte(`
[state]
pulled = false

[[box]]
pos = [0, 0, 0]
size = [0.1, 0.4, 0.1]
material = "diffuse"
hint = "lever"
on_use = 'pulled = true'
`), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "main.toml")
	if err := os.WriteFile(path, []byte(`
[[include]]
file = "lever.toml"
at = [1, 0, 0]
transform_origin = [0, 0, 0]
`), 0o644); err != nil {
		t.Fatal(err)
	}
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewManager(sc.Reactive)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Instantiate(sc); err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Truthy("pulled"); !ok || v {
		t.Fatalf("before: %v, %v; want false, true", v, ok)
	}
	if _, ok := m.Truthy("no_such_key"); ok {
		t.Fatal("an undeclared key should not be found")
	}
	ia := -1
	for i := range sc.Interactables {
		if sc.Interactables[i].Hint == "lever" {
			ia = i
		}
	}
	if ia < 0 {
		t.Fatal("lever interactable missing")
	}
	if err := m.HandleInteract(sc, &sc.Interactables[ia]); err != nil {
		t.Fatal(err)
	}
	if v, ok := m.Truthy("pulled"); !ok || !v {
		t.Fatalf("after: %v, %v; want true, true", v, ok)
	}
}
