package narrow

import (
	"slices"
	"testing"
)

func TestPatterns(t *testing.T) {
	existing := []string{"a.c", "b.c", "x/1.c", "x/2.c", "x/3.h", "x/y/1.c", "x/y/2.c", "z/1.c"}
	names := []string{"a.c", "x/1.c", "x/2.c", "x/y/1.c", "z/1.c", "z/*.c"}
	patterns := Patterns(names, existing)
	if want := []string{"a.c", "x/*.c", "x/y/1.c", "z/1.c"}; !slices.Equal(patterns, want) {
		t.Fatalf("got %q", patterns)
	}
	for name, want := range map[string]bool{"a.c": true, "b.c": false, "x/2.c": true, "x/3.h": false, "x/y/1.c": true, "x/y/2.c": false} {
		if matches(patterns, name) != want {
			t.Errorf("%s: %t", name, !want)
		}
	}
}
