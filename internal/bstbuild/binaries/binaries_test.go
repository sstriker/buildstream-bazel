package binaries

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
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

func TestKeepSearched(t *testing.T) {
	compiler, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("there is no compiler")
	}
	directory := t.TempDir()
	if err := os.WriteFile(directory+"/main.c", []byte("int main(void) { return 42; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for searched, want := range map[string]string{
		"":                                    "",
		"$ORIGIN/_solib_k8":                   "",
		"$ORIGIN/_solib_k8:/usr/lib/internal": "/usr/lib/internal",
		"/usr/lib/internal":                   "/usr/lib/internal",
	} {
		output := directory + "/output"
		command := exec.Command(compiler, "-o", output, directory+"/main.c", "-Wl,-rpath,"+searched)
		if text, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		before, _ := Needed(data)
		changed := KeepSearched(data, func(directory string) bool { return !strings.HasPrefix(directory, "$ORIGIN") })
		if changed != (searched != want) {
			t.Errorf("%q: got %v", searched, changed)
		}
		if after, _ := Needed(data); !slices.Equal(before, after) {
			t.Errorf("%q: needs %q instead of %q", searched, after, before)
		}
		got := ""
		entries, names := dynamicEntries(data)
		for _, entry := range entries {
			if entry.tag == entrySearched || entry.tag == entrySearchedLast {
				got = stringAt(data, names+entry.value)
			}
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", searched, got, want)
		}
		if err := os.WriteFile(output+".changed", data, 0o755); err != nil {
			t.Fatal(err)
		}
		var status *exec.ExitError
		if err := exec.Command(output + ".changed").Run(); !errors.As(err, &status) || status.ExitCode() != 42 {
			t.Errorf("%q: the program doesn't run: %v", searched, err)
		}
	}
}
