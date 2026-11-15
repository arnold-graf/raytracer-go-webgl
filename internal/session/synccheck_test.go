package session

import "testing"

func TestDetectClaps(t *testing.T) {
	const rate = 48000
	s := make([]float32, rate*2)
	for i := range s {
		s[i] = 0.01 * float32((i*7919)%13-6) / 6 // quiet noise
	}
	for _, at := range []int{rate / 2, rate/2 + 200, rate + rate/4} {
		for k := 0; k < 100; k++ {
			s[at+k] = 0.8
		}
	}
	got := DetectClaps(s, rate, 0.2, 0.3)
	// The second burst is inside the first one's refractory window.
	want := []int{rate / 2, rate + rate/4}
	if len(got) != len(want) {
		t.Fatalf("claps at %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("claps at %v, want %v", got, want)
		}
	}
}
