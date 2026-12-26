package app

import "testing"

// A teleport must not be heard as walking: it plays no step itself and leaves
// none owed to the ticks after it.
func TestAdvanceStrideIgnoresTeleports(t *testing.T) {
	accum, step := advanceStride(0.5, 2200)
	if step || accum != 0.5 {
		t.Fatalf("teleport: accum %v, step %v; want 0.5, false", accum, step)
	}
	for i := 0; i < 100; i++ {
		if accum, step = advanceStride(accum, 0); step {
			t.Fatalf("standing still after a teleport played a step at tick %d", i)
		}
	}
}

func TestAdvanceStrideStepsOncePerStride(t *testing.T) {
	const perTick, ticks = 0.1, 1000
	accum, steps := 0.0, 0
	for i := 0; i < ticks; i++ {
		var step bool
		if accum, step = advanceStride(accum, perTick); step {
			steps++
		}
	}
	walked := perTick * ticks
	if want := int(walked / strideLen); steps < want-1 || steps > want+1 {
		t.Fatalf("%d steps over %v m, want about %d", steps, walked, want)
	}
}
