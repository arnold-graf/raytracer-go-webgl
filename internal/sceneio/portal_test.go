package sceneio_test

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"raytracer/internal/sceneio"
	"raytracer/internal/vec"
)

func writeScene(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func near(a, b vec.V) bool { return a.Sub(b).Len() < 1e-6 }

// Two portals in one level, facing each other across a room: each links to
// the other, carries a point on its opening to the matching point on the
// other's, and turns "walking in" into "walking out" of the other.
func TestPortalPairInOneLevel(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "room.toml")
	writeScene(t, path, `
[[portal]]
id = "a"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
link = "#b"

[[portal]]
id = "b"
pos = [5, 0, 3]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
rotate_y = 90
link = "#a"
`)
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Portals) != 2 || len(sc.Cells) != 1 {
		t.Fatalf("portals %d cells %d, want 2 and 1", len(sc.Portals), len(sc.Cells))
	}
	a, b := sc.Portals[0], sc.Portals[1]
	if a.Link != 1 || b.Link != 0 {
		t.Fatalf("links %d %d, want 1 0", a.Link, b.Link)
	}
	if sc.Boxes[a.BoxIndex].Portal != 1 || sc.Boxes[b.BoxIndex].Portal != 2 {
		t.Fatal("opening boxes not marked with their portal slots")
	}
	if !sc.Boxes[a.BoxIndex].NoCollision || sc.Boxes[a.BoxIndex].CastsShadow() {
		t.Fatal("an opening must not collide or cast shadows")
	}
	// A point right of a's centre comes out left of b's centre (turned round).
	p := a.Center.Add(a.Right.Scale(0.3)).Add(a.Up.Scale(0.2))
	if got, want := a.ToLink.ToWorld(p), b.Center.Sub(b.Right.Scale(0.3)).Add(b.Up.Scale(0.2)); !near(got, want) {
		t.Fatalf("point through a: %v, want %v", got, want)
	}
	// Walking into a's front comes out of b's front.
	if got := a.ToLink.RotateDir(a.Normal.Scale(-1)); !near(got, b.Normal) {
		t.Fatalf("direction through a: %v, want %v", got, b.Normal)
	}
	// And back again.
	if got := b.ToLink.ToWorld(a.ToLink.ToWorld(p)); !near(got, p) {
		t.Fatalf("there and back: %v, want %v", got, p)
	}
}

// A portal leading to another level loads that level as a cell beside this
// one, terrain and all, and joins the two portals.
func TestPortalLoadsLinkedLevelAsCell(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home.toml")
	away := filepath.Join(dir, "away.toml")
	writeScene(t, home, `
[environment]
sky = "night_stars"

[[box]]
material = "diffuse"
pos = [-5, 0, -5]
size = [10, 3, 10]

[[portal]]
id = "door"
pos = [0, 0, 4]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
link = "away.toml#gate"
`)
	writeScene(t, away, `
[environment]
sky = "night_storm"

[[terrain]]
origin = [-20.0, 0.0, -20.0]
size = [40.0, 40.0]

[[point]]
id = "arrival"
pos = [0, 0, -3]
floor_y = 0

[[portal]]
id = "gate"
pos = [0, 0, -4]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
link = "home.toml#door"
`)
	sc, err := sceneio.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(sc.Cells) != 2 {
		t.Fatalf("cells = %d, want 2", len(sc.Cells))
	}
	off := sc.Cells[1].Offset.X
	if off < 2000 {
		t.Fatalf("away level at x %+.0f, want well clear of home", off)
	}
	if sc.Cells[0].Env.Sky == sc.Cells[1].Env.Sky {
		t.Fatal("each level should keep its own sky")
	}
	if len(sc.Terrains) != 1 || math.Abs(sc.Terrains[0].OriginX-(-20+off)) > 1e-9 {
		t.Fatalf("away level's terrain not moved with it: %d terrains", len(sc.Terrains))
	}
	gate := sc.Portals[1]
	if gate.Cell != 1 || gate.Link != 0 || sc.Portals[0].Link != 1 {
		t.Fatalf("gate cell %d link %d, door link %d", gate.Cell, gate.Link, sc.Portals[0].Link)
	}
	if sc.CellAt(gate.Center) != 1 || sc.CellAt(sc.Portals[0].Center) != 0 {
		t.Fatal("CellAt does not tell the levels apart")
	}
	pt, ok := sc.PointByID("arrival")
	if !ok || math.Abs(pt.Pos.X-off) > 1e-9 {
		t.Fatalf("away level's point not moved with it: %v %v", pt.Pos, ok)
	}
}

func TestPortalWithoutPartnerFails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lonely.toml")
	writeScene(t, path, `
[[portal]]
id = "a"
pos = [0, 0, 0]
width = 1
height = 2
link = "#nowhere"
`)
	_, err := sceneio.Load(path)
	if err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("err = %v, want one naming the missing portal", err)
	}
}

func TestPortalCrossingNeedsTheOpening(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "room.toml")
	writeScene(t, path, `
[[portal]]
id = "a"
pos = [0, 0, 0]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
link = "#b"

[[portal]]
id = "b"
pos = [10, 0, 0]
anchor = [0.5, 0, 0.5]
width = 1
height = 2
link = "#a"
`)
	sc, err := sceneio.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if i, ok := sc.PortalCrossed(vec.New(0.2, 1, -0.3), vec.New(0.2, 1, 0.3)); !ok || i != 0 {
		t.Fatalf("through a: %d %v", i, ok)
	}
	if _, ok := sc.PortalCrossed(vec.New(0.9, 1, -0.3), vec.New(0.9, 1, 0.3)); ok {
		t.Fatal("beside the opening is not through it")
	}
	if _, ok := sc.PortalCrossed(vec.New(0.2, 1, -0.6), vec.New(0.2, 1, -0.3)); ok {
		t.Fatal("not reaching the plane is not crossing it")
	}
}
