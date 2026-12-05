package door

import (
	"testing"

	"raytracer/internal/vec"
)

// A door with OpenWhen follows its state key through SyncState, even with
// CanClose off, and ignores keys that do not exist.
func TestSyncStateOpensAndClosesStateDoor(t *testing.T) {
	sc, mgr := testDoorScene(t)
	mgr.agents[0].OpenWhen = "lever_pulled"
	mgr.agents[0].CanClose = false
	player := vec.New(5, 1.6, 5)
	state := map[string]bool{}
	lookup := func(k string) (bool, bool) { v, ok := state[k]; return v, ok }

	if mgr.SyncState(lookup, player) {
		t.Fatal("a missing key must not move the door")
	}
	state["lever_pulled"] = true
	if !mgr.SyncState(lookup, player) {
		t.Fatal("key turned true: the door should start opening")
	}
	for i := 0; i < 120; i++ {
		mgr.Update(sc, player, 0, 1.75, 1.0/60.0)
	}
	if mgr.agents[0].State != stateOpen {
		t.Fatalf("state = %q, want open", mgr.agents[0].State)
	}
	if mgr.SyncState(lookup, player) {
		t.Fatal("an open door whose key stays true must not move again")
	}
	state["lever_pulled"] = false
	if !mgr.SyncState(lookup, player) {
		t.Fatal("key turned false: the door should start closing, CanClose or not")
	}
}
