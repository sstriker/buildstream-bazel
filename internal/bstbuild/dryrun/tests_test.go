package dryrun

import "testing"

func TestStepsOf(t *testing.T) {
	steps := stepsOf([]process{
		{ID: 1, Program: "/usr/bin/make"},
		{ID: 2, Parent: 1, Program: "/bin/sh"},
		{ID: 3, Parent: 2, Program: "/build/prog"},
		{ID: 4, Parent: 1, Program: "/bin/sh"},
		{ID: 5, Parent: 4},
		{ID: 6, Parent: 5, Program: "/usr/bin/make"},
		{ID: 7, Parent: 6},
		{ID: 8, Parent: 7, Program: "/build/other"},
	})
	if steps[0] != nil || steps[3] != nil || steps[4] != nil || steps[5] != nil {
		t.Error("something that runs make is a step")
	}
	if steps[1] == nil || steps[2] != steps[1] || steps[7] == nil || steps[7] == steps[1] {
		t.Errorf("steps are %v", steps)
	}
}
