package app

import (
	"testing"
	"time"
)

// A capped game on a 120 Hz display must trace 60 frames a second although its
// Draws come slightly early or late, also after a slow frame, and never more.
func TestCapKeepsItsRate(t *testing.T) {
	const second = 120
	start := time.Unix(1000, 0)
	var deadline time.Time
	traced := 0
	for i := 0; i < 10*second; i++ {
		now := start.Add(time.Duration(i) * time.Second / second)
		now = now.Add([]time.Duration{0, -400, 300, -200, 500, -500}[i%6] * time.Microsecond)
		if i > 300 && i < 310 {
			continue // a hitch
		}
		var due bool
		if due, deadline = traceDue(now, deadline, time.Second/60); due {
			traced++
		}
	}
	if traced < 590 || traced > 602 {
		t.Errorf("%d frames in ten seconds, want about 595", traced)
	}
}
