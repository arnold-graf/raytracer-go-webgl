package sceneparam

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIncludeStatePropDeps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scene.toml")
	if err := os.WriteFile(path, []byte(`
[state]
lit = true

[[include]]
file = "chair.toml"

[[include]]
file = "lamp.toml"
props = { on = 'lit', height = 2.0 }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	deps, err := IncludeStatePropDeps(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 0 {
		t.Fatalf("chair deps = %+v, want none", deps)
	}
	deps, err = IncludeStatePropDeps(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(deps) != 1 || deps[0].Prop != "on" || deps[0].StateKey != "lit" {
		t.Fatalf("lamp deps = %+v, want on <- lit", deps)
	}
}
