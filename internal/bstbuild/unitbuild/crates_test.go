package unitbuild

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

func TestSchedule(t *testing.T) {
	recipe := func(uses ...string) *units.Recipe {
		r := &units.Recipe{Inputs: map[int]*units.Input{}, Crate: &units.Crate{}}
		for i, name := range uses {
			r.Inputs[i] = &units.Input{Recipes: []string{name}}
		}
		return r
	}
	const a, b, c, d, e, object = "0a", "1b", "2c", "3d", "4e", "5f"
	recipes := map[string]*units.Recipe{
		a: recipe(), b: recipe(a, object), c: recipe(b), d: recipe(c, a), e: recipe(b),
		object: {Compiler: "cc1"},
	}
	s := newSchedule(recipes, 10, 4)
	if len(s.positions) != 5 {
		t.Errorf("positions = %v", s.positions)
	}
	for name, level := range map[string]int{a: 0, b: 1, c: 2, d: 3, e: 2} {
		if s.positions[name].round != level {
			t.Errorf("%s is in round %d instead of %d", name, s.positions[name].round, level)
		}
	}
	closure := map[string]bool{}
	s.closure(d, closure)
	if len(closure) != 4 || closure[e] {
		t.Errorf("closure = %v", closure)
	}
	// With too few of these, crates that need each other are in the same group.
	s = newSchedule(recipes, 3, 4)
	if s.positions[c].round != 2 || s.positions[c] != s.positions[d] || s.positions[e].round != 2 {
		t.Errorf("positions = %v", s.positions)
	}
}
