package binaries

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"testing"
)

func TestNeeded(t *testing.T) {
	readelf, err := exec.LookPath("readelf")
	if err != nil {
		t.Skip(err)
	}
	needed := regexp.MustCompile(`\(NEEDED\).*\[(.*)\]`)
	for _, name := range []string{"/bin/sh", "/usr/bin/env", "/usr/bin/git", "/usr/bin/python3"} {
		data, err := os.ReadFile(name)
		if err != nil {
			continue
		}
		output, err := exec.Command(readelf, "-dW", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		var expected []string
		for _, match := range needed.FindAllSubmatch(output, -1) {
			expected = append(expected, string(match[1]))
		}
		if found, compiled := Needed(data); !compiled || !slices.Equal(found, expected) {
			t.Errorf("%s needs %q instead of %q", name, found, expected)
		}
		if !IsProgram(data) {
			t.Errorf("%s isn't a program", name)
		}
	}
	if _, compiled := Needed([]byte("#!/bin/sh\n")); compiled {
		t.Error("a script counts as compiled")
	}
	if found, _ := Needed([]byte("\x7fELF\x02\x01")); found != nil {
		t.Errorf("found %q in a truncated file", found)
	}
}
