package door

import (
	"testing"
)

// A bolted door refuses the wrong side, opens from the right one, and is an
// ordinary door from then on, also across a hot reload.
func TestBoltedDoorOpensFromItsSideOnly(t *testing.T) {
	sc, mgr := testDoorScene(t)
	a := &mgr.agents[0]
	n := a.closedFaceNormal(a.Panels[0])
	front, back := a.Panels[0].Hinge.Add(n), a.Panels[0].Hinge.Sub(n)
	for _, side := range []float64{1, -1} {
		a.Bolt, a.State = side, stateClosed
		in, out := front, back
		if side < 0 {
			in, out = back, front
		}
		mgr.agentToggle(a, out)
		if a.State != stateClosed || a.Bolt == 0 {
			t.Fatalf("bolt %v: opened from outside", side)
		}
		mgr.agentToggle(a, in)
		if a.State != stateOpening || a.Bolt != 0 {
			t.Fatalf("bolt %v: state %q, bolt %v from inside", side, a.State, a.Bolt)
		}
		a.State = stateClosed
		mgr.agentToggle(a, out)
		if a.State != stateOpening {
			t.Fatalf("bolt %v: still shut from outside once drawn", side)
		}
	}
	saved := mgr.Snapshot(sc)
	a.Bolt = 1
	mgr.Restore(sc, saved)
	if a.Bolt != 0 {
		t.Fatal("reload bolted the door again")
	}
}
