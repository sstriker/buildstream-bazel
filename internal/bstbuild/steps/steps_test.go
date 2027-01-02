package steps

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// standInProgram is a converter that asks for a source, then for an artifact, and is done once it
// has both. With REFUSES as content of a.c, it only converts complete sources.
const standInProgram = `#!/bin/sh
sources=$3 output=$5 dependency=${6#dep.bst=}
mkdir -p "$output"
kept=$(sed -n 's/.*"kept": *"\([^"]*\)".*/\1/p' options.json)
if [ -e "$sources/tree/full" ]; then
	kept=$sources/tree
elif [ ! -e "$kept/a.c" ]; then
	echo '["a.c"]' > "$output/needed_sources.json"
	exit
elif grep -q REFUSES "$kept/a.c"; then
	echo a message
	echo '{"code": "introspection-error", "message": "", "tier": 2}' > "$output/failure.json"
	exit
fi
if [ ! -e "$dependency/actual" ]; then
	echo '["dep.bst"]' > "$output/needed.json"
	exit
fi
mkdir -p "$output/interface"
touch "$output/interface/complete"
cp "$kept/a.c" "$output/interface/"
`

type fixture struct {
	t        *testing.T
	attempts []string
	in       AttemptInputs
	provide  ProvideInputs
}

func newFixture(t *testing.T, source string) *fixture {
	t.Chdir(t.TempDir())
	f := &fixture{t: t}
	f.write("program", standInProgram)
	f.write("complete/tree/a.c", source)
	f.write("complete/tree/full", "")
	f.write("narrowed/tree/a.c", "")
	f.write("interface/placeholder", "")
	f.write("artifact/actual", "")
	f.in = AttemptInputs{
		Program: "program", Converter: "converter", Rootfs: "/", Sources: "narrowed", Discover: true,
		Dependencies: map[string]Dependency{"dep.bst": {Interface: "interface"}},
	}
	f.provide = ProvideInputs{Complete: "complete", Artifacts: map[string]string{"dep.bst": "artifact"}}
	return f
}

func (f *fixture) write(name, contents string) {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(contents), 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// attempt does what the actions of one do.
func (f *fixture) attempt() error {
	in, i := f.in, len(f.attempts)
	in.Options, in.Previous = map[string]any{}, f.attempts
	if i > 0 {
		in.Given = fmt.Sprintf("given%d", i)
		f.provide.Previous = f.attempts
		if err := Provide(&f.provide, in.Given); err != nil {
			return err
		}
	}
	f.attempts = append(f.attempts, fmt.Sprintf("attempt%d", i))
	return Attempt(&in, f.attempts[i], os.Stderr)
}

func (f *fixture) check(expected string) {
	f.t.Helper()
	for range 4 {
		if err := f.attempt(); err != nil {
			f.t.Fatal(err)
		}
	}
	if final := Final(f.attempts); final != expected {
		f.t.Fatalf("%q is final instead of %s", final, expected)
	}
	if !artifact.Exists("attempt3/skipped") || !artifact.Exists("given3/skipped") {
		f.t.Error("the last attempt did something")
	}
	if err := Interface(f.attempts, "result"); err != nil || !artifact.Exists("result/a.c") {
		f.t.Errorf("no interface: %v", err)
	}
}

func TestAttempts(t *testing.T) {
	f := newFixture(t, "code")
	f.check("attempt2")
	if artifact.Exists("given1/artifacts") || !artifact.Exists("given2/artifacts/dep.bst/actual") || artifact.Exists("given2/complete") {
		t.Error("attempts got something else than what these asked for")
	}
}

func TestKnownNeeds(t *testing.T) {
	f := newFixture(t, "code")
	f.in.Known = []string{"dep.bst"}
	f.in.Dependencies["dep.bst"] = Dependency{Interface: "interface", Artifact: "artifact"}
	f.check("attempt1")

	f = newFixture(t, "code")
	f.in.Discover = false
	if err := f.attempt(); err != nil {
		t.Fatal(err)
	}
	if err := f.attempt(); err == nil || !strings.Contains(err.Error(), "dep.bst") {
		t.Errorf("this doesn't tell what needed.json lacks: %v", err)
	}
}

func TestCompleteSources(t *testing.T) {
	f := newFixture(t, "REFUSES")
	f.in.Known = []string{"dep.bst"}
	f.in.Dependencies["dep.bst"] = Dependency{Interface: "interface", Artifact: "artifact"}
	f.check("attempt2")
	if !artifact.Exists("attempt1/needs_code") || !artifact.Exists("given2/complete/tree/full") {
		t.Error("the last attempt didn't get all sources")
	}
	if got, err := os.ReadFile("attempt1/needs_code"); err != nil || !strings.Contains(string(got), "a message") {
		t.Errorf("needs_code lacks what the program wrote: %q, %v", got, err)
	}
}

func TestUnfinished(t *testing.T) {
	f := newFixture(t, "code")
	if err := f.attempt(); err != nil {
		t.Fatal(err)
	}
	if err := Interface(f.attempts, "result"); err == nil || !strings.Contains(err.Error(), "a.c") {
		t.Errorf("this doesn't tell what is missing: %v", err)
	}
}

// generator is a converter that asks for one source after the other.
const generator = `#!/bin/sh
output=$5
mkdir -p "$output"
kept=$(sed -n 's/.*"kept": *"\([^"]*\)".*/\1/p' options.json)
for name in x/1.c x/2.c y/1.c y/2.c; do
	if [ ! -e "$kept/$name" ]; then
		echo "[\"$name\"]" > "$output/needed_sources.json"
		exit
	fi
done
`

func TestWiden(t *testing.T) {
	f := newFixture(t, "")
	f.write("program", generator)
	f.write("narrowed/narrowed.json", `["x/1.c", "x/2.c", "x/3.c", "y/1.c", "y/2.c", "y/3.c", "y/z/1.c", "y/1.h"]`)
	for _, name := range []string{"x/1.c", "x/2.c", "x/3.c", "y/1.c", "y/2.c", "y/3.c", "y/z/1.c", "y/1.h"} {
		f.write("complete/tree/"+name, "")
	}
	for range 5 {
		if err := f.attempt(); err != nil {
			t.Fatal(err)
		}
	}
	if final := Final(f.attempts); final != "attempt3" {
		t.Errorf("%q is final", final)
	}
	for _, name := range []string{"x/3.c", "y/z/1.c", "y/1.h"} {
		if artifact.Exists("given3/kept/" + name) {
			t.Errorf("this got %s", name)
		}
	}
	if !artifact.Exists("given3/kept/y/3.c") {
		t.Error("this only got what it asked for")
	}
}

// TestSecondConversion checks that one starts with what the first needed.
func TestSecondConversion(t *testing.T) {
	f := newFixture(t, "code")
	f.check("attempt2")
	f.provide.Previous, f.provide.Earlier = nil, f.attempts
	if err := Provide(&f.provide, "given"); err != nil {
		t.Fatal(err)
	}
	in := f.in
	in.Options, in.Given, in.Programs = map[string]any{}, "given", &Programs{Attempts: f.attempts, Artifact: "artifact"}
	if err := Attempt(&in, "second", os.Stderr); err != nil {
		t.Fatal(err)
	}
	if !artifact.Exists("second/final") {
		t.Error("this takes another attempt")
	}
}

// continuingProgram is a converter that starts over if it can't continue.
const continuingProgram = `#!/bin/sh
mkdir -p "$5"
if grep -q '"continues": *"[^"]*/second"' options.json; then
	echo continued >> ../log
	if [ -e ../fails ]; then
		touch "$5/not_continued"
	fi
else
	echo started >> ../log
fi
`

// TestContinues checks that a conversion continues after the attempt that succeeded, and what
// happens if that doesn't work.
func TestContinues(t *testing.T) {
	for _, test := range []struct{ name, unfinished, fails, expected string }{
		{"continues", "archive", "", "continued\n"},
		{"starts over", "archive", "fails", "continued\nstarted\n"},
		{"empty", "", "", "started\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, "code")
			f.write("program", continuingProgram)
			f.write("first", "")
			f.write("second", test.unfinished)
			f.write("one/result/needed_sources.json", "[]")
			f.write("two/final", "")
			f.write("two/result/programs.json", "{}")
			if test.fails != "" {
				f.write(test.fails, "")
			}
			in := f.in
			in.Options = map[string]any{}
			in.Programs = &Programs{Attempts: []string{"one", "two"}, Artifact: "artifact", Unfinished: []string{"first", "second"}}
			if err := Attempt(&in, "output", os.Stderr); err != nil {
				t.Fatal(err)
			}
			if log, err := os.ReadFile("log"); err != nil || string(log) != test.expected {
				t.Errorf("got %q, %v", log, err)
			}
			if !artifact.Exists("output/final") {
				t.Error("this isn't final")
			}
		})
	}
}

func TestNeeded(t *testing.T) {
	f := newFixture(t, "code")
	f.write("narrowed/narrowed.json", `["a.c", "b.c", "x/1.c", "x/2.c"]`)
	f.write("narrowed/kept.json", `["x/3.c"]`)
	f.check("attempt2")
	f.write("attempt2/result/used_sources.json", `["a.c"]`)
	f.write("other/result/needed_sources.json", `["b.c", "x/1.c", "x/2.c"]`)
	f.write("other/result/used_sources.json", `["x/1.c", "x/2.c", "x/3.c"]`)
	f.write("configure_sources/kept.json", `["version.h"]`)
	f.write("configure_0/result/needed_sources.json", `["b", "a", "c", "d", "e", "f"]`)
	f.write("configure_1/result/failure.json", `{"tier": 1, "code": "not-configured-separately", "message": "no"}`)
	f.write("convert_0.times", "[    1.0] + make\n[   20.5] + make install\n[   21.0] Done\ntotal 25\n")
	err := Needed(&NeededInputs{
		Element: "e.bst", Narrowed: "narrowed", Attempts: append(f.attempts, "other"),
		Configured: []string{"configure_sources", "configure_0", "configure_1"}, Times: []string{"convert_0.times"},
	})
	if want := `NEEDED<{"attempts":{"e.bst":["configure_0: b a c d e and 1 others","attempt0: a.c","attempt1: dep.bst","other: b.c x/1.c x/2.c","configure_1, so each one configures it again: no"]},"configure_sources":{"e.bst":["a","b","c","d","e","f","version.h"]},"needed":{"e.bst":["dep.bst"]},"needed_later":{"e.bst":["dep.bst"]},"sources":{"e.bst":["a.c","x/*.c"]},"times":{"e.bst":["convert_0: 20 s from \"+ make\" to \"+ make install\"","convert_0: 25 s in total"]}}>`; err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}

// TestNeededLater has elements that only some conversions of one that runs programs need.
func TestNeededLater(t *testing.T) {
	f := newFixture(t, "code")
	for name, built := range map[string]string{
		"configure_0": `["a.bst"]`, "programs_0": `["b.bst"]`, "programs_1": `["b.bst", "c.bst"]`,
		"convert_0": `["a.bst", "b.bst", "c.bst", "d.bst"]`, "convert_1": `["a.bst", "b.bst", "c.bst", "d.bst", "e.bst"]`,
	} {
		f.write(name+"/built.json", built)
	}
	f.write("programs_1/final", "")
	f.write("convert_1/final", "")
	in := &NeededInputs{Attempts: []string{"programs_0", "programs_1", "convert_0", "convert_1"}, Configured: []string{"configure_0"}}
	names, err := readNames("convert_1/built.json")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := in.onlyLater(names); err != nil || strings.Join(got, " ") != "d.bst e.bst" {
		t.Errorf("got %q, %v", got, err)
	}
}

// TestNeededOfFailed is for when only an attempt with all sources succeeds.
func TestNeededOfFailed(t *testing.T) {
	f := newFixture(t, "code")
	f.write("narrowed/narrowed.json", `["b.c"]`)
	f.write("narrowed/kept.json", `["a.c"]`)
	f.write("first/needs_code", "broken")
	f.write("second/final", "")
	err := Needed(&NeededInputs{Element: "e.bst", Narrowed: "narrowed", Attempts: []string{"first", "second"}})
	if err == nil || !strings.Contains(err.Error(), `"first: all sources, as it failed without: broken"`) || !strings.Contains(err.Error(), `"sources":{"e.bst":["a.c"]}`) {
		t.Errorf("got %v", err)
	}
}

func TestSummarize(t *testing.T) {
	short := "a.c:1: error: x\nmake: *** [a.o] Error 1\n"
	if got := string(summarize([]byte(short))); got != short {
		t.Errorf("got %q", got)
	}
	filler := strings.Repeat("checking for something... yes\n", 500)
	long := strings.Repeat("x", 1000)
	got := string(summarize([]byte(filler + "tool: no idea\nmake[1]: *** [Makefile:2: b.o] Error 1\nmake[1]: *** Waiting for unfinished jobs....\n" + filler + long + " error: y\n" + filler + "end\n")))
	head, tail, _ := strings.Cut(got, "\n[...]\n")
	if want := "tool: no idea\nmake[1]: *** [Makefile:2: b.o] Error 1\nchecking for something... yes\n" + long[:500] + "[...]"; head != want {
		t.Errorf("got %q", head)
	}
	if len(tail) != maximumMessages || !strings.HasSuffix(tail, "end\n") {
		t.Errorf("got %q", tail)
	}
}
