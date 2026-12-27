package gpuscene

import (
	"os"
	"regexp"
	"strconv"
	"testing"
)

// TestConstantsMatchShader checks the constants both sides spell out: a light
// culled by different numbers on the CPU and the GPU ends in a visible edge.
func TestConstantsMatchShader(t *testing.T) {
	src, err := os.ReadFile("../metal/msl/types.h")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]float64{
		"RAY_EPSILON":           RayEpsilon,
		"LIGHT_CULL_EPS":        LightCullEps,
		"LIGHT_ATTEN_BASE":      LightAttenBase,
		"LIGHT_ATTEN_QUADRATIC": LightAttenQuadratic,
	} {
		m := regexp.MustCompile(`constant float ` + name + ` = ([0-9.e+-]+);`).FindSubmatch(src)
		if m == nil {
			t.Errorf("%s is not declared in msl/types.h", name)
			continue
		}
		if got, err := strconv.ParseFloat(string(m[1]), 64); err != nil || got != want {
			t.Errorf("%s: shader has %s, Go has %g", name, m[1], want)
		}
	}
}
