package sceneparam

import (
	"strings"
	"testing"
)

// A # let inside a nested loop may use that loop's variable.
func TestNestedLoopLetSeesInnerVariable(t *testing.T) {
	src := "# for i in range(2)\n# let a = i * 10\n  # for j in range(2)\n  # let b = a + j\nv = 'b'\n  # endfor\n# endfor\n"
	out, err := expandDirectives(src, NewEnv())
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(out), " ")
	if want := "v = 0 v = 1 v = 10 v = 11"; got != want {
		t.Fatalf("expanded %q, want %q", got, want)
	}
}
