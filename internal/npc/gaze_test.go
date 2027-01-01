package npc

import (
	"math"
	"testing"

	"raytracer/internal/scene"
	"raytracer/internal/vec"
)

// gazer stands at the origin facing -Z, with a look that has only eyes.
func gazer(t *testing.T, walls ...scene.Box) (*Manager, *scene.Scene) {
	t.Helper()
	look := &scene.Scene{}
	for _, e := range []struct {
		joint string
		x     float64
	}{{"eye_l", -0.03}, {"eye_r", 0.03}} {
		at := vec.New(e.x, 1.65, -0.07)
		before := scene.CountPrimitives(look)
		look.Spheres = append(look.Spheres, scene.Sphere{Radius: 0.012, Surface: scene.Surface{Xform: scene.Translation(at)}})
		look.JointParts = append(look.JointParts, scene.JointPart{Joint: e.joint, From: before, To: scene.CountPrimitives(look), Pivot: at})
	}
	sc := &scene.Scene{Boxes: append([]scene.Box{{Min: vec.New(-10, -0.2, -10), Max: vec.New(10, 0, 10)}}, walls...)}
	sc.NPCSpawns = []scene.NPCSpawn{{Rig: "data/rigs/humanoid.yaml", Look: look}}
	m := NewManager()
	t.Cleanup(m.Destroy)
	if err := m.Instantiate(sc, FootWorld(sc)); err != nil {
		t.Fatal(err)
	}
	return m, sc
}

// missBy is the angle between where the eyes point and the target.
func missBy(m *Manager, target vec.V) float64 {
	a := &m.agents[0]
	yaw, pitch := a.Body.Aim(a.Rig, a.Driver.World, target)
	return math.Hypot(yaw-a.gaze.face.Yaw, pitch-a.gaze.face.Pitch) * 180 / math.Pi
}

func TestGazeFindsThePlayer(t *testing.T) {
	wall := scene.Box{Min: vec.New(-3, 0, -1.2), Max: vec.New(3, 3, -1)}
	for _, c := range []struct {
		name   string
		player vec.V
		walls  []scene.Box
		sees   bool
	}{
		{"ahead", vec.New(0.3, 1.6, -2), nil, true},
		{"to the side", vec.New(3, 1.6, -1), nil, true},
		{"behind", vec.New(0, 1.6, 3), nil, false},
		{"far off", vec.New(0, 1.6, -9), nil, false},
		{"behind a wall", vec.New(0, 1.6, -2), []scene.Box{wall}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, sc := gazer(t, c.walls...)
			m.LookAt(c.player)
			for i := 0; i < 150; i++ {
				m.Update(sc, FootWorld(sc), 1.0/60)
			}
			g := m.agents[0].gaze
			if g.notices != c.sees {
				t.Fatalf("notices = %v, want %v", g.notices, c.sees)
			}
			if miss := missBy(m, c.player); c.sees && miss > 3 {
				t.Fatalf("the eyes are %.1f degrees off the player", miss)
			}
			if h := m.agents[0].Driver.HeadYaw; math.Abs(h) > headYawMax+0.05 {
				t.Fatalf("the head is turned %.2f rad", h)
			}
		})
	}
}

func TestBlinks(t *testing.T) {
	m, sc := gazer(t)
	shut, blinks := 0, 0
	was := false
	const ticks = 60 * 60
	for i := 0; i < ticks; i++ {
		m.Update(sc, FootWorld(sc), 1.0/60)
		is := m.agents[0].gaze.face.Lid > 0.9
		if is && !was {
			blinks++
			if blinks == 1 {
				t.Logf("first blink at tick %d", i)
			}
		}
		if is {
			shut++
		}
		was = is
	}
	if blinks < 8 || blinks > 32 || shut > ticks/20 {
		t.Fatalf("%d blinks in a minute, eyes shut for %d of %d ticks", blinks, shut, ticks)
	}
}
