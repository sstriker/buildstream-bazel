package units

import (
	"slices"
	"testing"
)

func TestInsertAfter(t *testing.T) {
	got := InsertAfter([]string{"-o", "a", "b.o", "-lc"}, map[int][]string{2: {"b.1.o", "b.2.o"}, 3: {"marker.o"}})
	if want := []string{"-o", "a", "b.o", "b.1.o", "b.2.o", "-lc", "marker.o"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}
