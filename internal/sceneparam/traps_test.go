package sceneparam

import (
	"strings"
	"testing"
)

// Comments, apostrophes and include-prop function calls used to break
// expansion (see SCENES.README.md history); these pin the fixed behaviour.
func TestExpandCommentsAndQuotes(t *testing.T) {
	src := `[props]
width = 3.0   # a number with a comment
n = 5

[const]
half = 'width / 2'   # trailing comment: it's not part of the value

[[box]] # header comment with = and it's apostrophe
pos_x = 'half'  # it's centred
hint = "Don't # touch"
label = "say 'hi'"

[[include]]
file = "x.toml"
props = { count = 'floor(n / 2)', last = 'n == 5', act = 'toggle(light_on)', text = 'void f (int x) {' }  # it's fine
`
	out, err := Expand("traps.toml", []byte(src), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{
		"[[box]] # header comment with = and it's apostrophe",
		"pos_x = 1.5  # it's centred",
		`hint = "Don't # touch"`,
		`label = "say 'hi'"`,
		"count = 2",
		"last = true",
		"act = 'toggle(light_on)'",
		"text = 'void f (int x) {'",
		"}  # it's fine",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestExpandIncludePropTypoStillFails(t *testing.T) {
	src := "[props]\nn = 1\n\n[[include]]\nfile = \"x.toml\"\nprops = { count = 'nn + 1' }\n"
	if _, err := Expand("typo.toml", []byte(src), nil); err == nil {
		t.Fatal("expected an unknown-name error for a plain expression")
	}
}
