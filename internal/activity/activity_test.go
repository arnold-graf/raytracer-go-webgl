package activity

import "testing"

func TestBeginEnd(t *testing.T) {
	for range 2 {
		if !Begin() || !Begin() {
			t.Fatal("macOS did not take the activity")
		}
		End()
		End()
	}
}
