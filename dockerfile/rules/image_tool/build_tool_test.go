package main

import (
	"reflect"
	"testing"
)

func TestParseGoals(t *testing.T) {
	for _, test := range []struct {
		name      string
		arguments []string
		want      goals
	}{
		{"make", nil, goals{directory: "."}},
		{"make", []string{"-j", "4", "-C", "b", "DESTDIR=/out", "install"}, goals{"b", []string{"install"}, []string{"DESTDIR=/out"}}},
		{"make", []string{"-j", "all"}, goals{directory: ".", names: []string{"all"}}},
		{"cmake", []string{"-C", "b", "--parallel", "8", "--target", "install", "--config", "Release", "--", "-k"}, goals{directory: "b", names: []string{"install"}}},
	} {
		got, err := parseGoals(test.name, test.arguments)
		if err != nil || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s %v: got %+v, %v", test.name, test.arguments, got, err)
		}
	}
	if _, err := parseGoals("make", []string{"-f", "other.mk"}); err == nil {
		t.Error("-f is not supported, but this has no error")
	}
}

func TestDirectories(t *testing.T) {
	for _, test := range []struct {
		arguments     []string
		build, source string
	}{
		{[]string{"-S", "src", "-B", "b", "-G", "Ninja"}, "b", "src"},
		{[]string{"-Bb", "-Ssrc", "-DA=B"}, "b", "src"},
		{[]string{"-D", "A=B", ".."}, ".", ""},
	} {
		if build, source := directories(test.arguments); build != test.build || source != test.source {
			t.Errorf("%v: got %s and %s", test.arguments, build, source)
		}
	}
}
