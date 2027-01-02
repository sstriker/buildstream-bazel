// Command update-needed updates needed.json of a project, after a build of all its elements.
//
//	update-needed [-sources <element>]... <directory of needed.json and elements.json> [<command>...]
//
// The command is the one to build with, up to and including "build". The default is
// bonanza_bazel build. It gets run in the current directory.
//
// For each element that gets built with its own commands, needed.json has the ones in
// its sandbox of which it needs what these build, rather than just their interface.
// An element that isn't in there gets built with everything, so gets built again if
// anything in its sandbox changes. One that needs more than what is in there has to be
// built twice. Rules find out about both, but can only tell in the form of an error.
//
// Names that start with "integration:" are programs. These are for elements that read what
// integration commands create with that program.
//
// Elements in partly_known are ones that this hasn't been done for since there are interfaces
// of elements that filter others, or that use Autotools, Make or scripts. This also prints which
// interfaces aren't accurate, and don't get used for that reason.
//
// With -sources, this instead updates which sources the conversion of an element needs the
// contents of, and the commands that configure it, and which elements it needs if that isn't
// known. That is for conversions that are actions, see bonanza/rules/element_actions.bzl.
// Each time that one asks for more, it takes another attempt. That matters most to elements
// that compile and run many programs. It takes a build of just that element. A list that is
// out of date costs such an attempt again, but doesn't affect the result. What configuring an
// element no longer needs remains listed, so delete its entry first to find out.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// parts is the same as in bonanza/rules/extensions.bzl.
const parts = 8

// findings is what the error of a needed_elements() has.
type findings struct {
	Attempts         map[string][]string `json:"attempts"`
	ConfigureSources map[string][]string `json:"configure_sources"`
	Needed           map[string][]string `json:"needed"`
	NeededLater      map[string][]string `json:"needed_later"`
	Sources          map[string][]string `json:"sources"`
	Times            map[string][]string `json:"times"`
	Differences      map[string][]string `json:"differences"`
}

var marked = regexp.MustCompile(`(?s)NEEDED<(\{.*?\})>`)

// parse returns false if that isn't what went wrong.
func parse(output []byte) (findings, bool) {
	var result findings
	match := marked.FindSubmatch(output)
	return result, match != nil && json.Unmarshal(match[1], &result) == nil
}

// merge updates the contents of needed.json, without elements that are gone. It returns how
// many elements there are, and how many of these changed.
func merge(known map[string]json.RawMessage, found map[string][]string, elements map[string]json.RawMessage) (count, changed int, err error) {
	var needed map[string][]string
	var partlyKnown []string
	if err := errors.Join(json.Unmarshal(known["needed"], &needed), json.Unmarshal(known["partly_known"], &partlyKnown)); err != nil {
		return 0, 0, err
	}
	exists := func(name string) bool { return elements[name] != nil }
	result := maps.Clone(needed)
	maps.Copy(result, found)
	maps.DeleteFunc(result, func(name string, _ []string) bool { return !exists(name) })
	for name, others := range result {
		others = slices.DeleteFunc(append([]string{}, others...), func(other string) bool {
			return !exists(other) && !strings.HasPrefix(other, "integration:")
		})
		result[name] = others
		if before, ok := needed[name]; !ok || !slices.Equal(before, others) {
			changed++
		}
	}
	partlyKnown = slices.DeleteFunc(append([]string{}, partlyKnown...), func(name string) bool {
		_, isFound := found[name]
		return isFound || !exists(name)
	})
	if known["needed"], err = json.Marshal(result); err != nil {
		return 0, 0, err
	}
	known["partly_known"], err = json.Marshal(partlyKnown)
	return len(result), changed, err
}

// build returns what is in the error of a target that always fails.
func build(command []string, target string) (findings, error) {
	output, err := exec.Command(command[0], append(slices.Clone(command[1:]), target)...).CombinedOutput()
	result, ok := parse(output)
	if !ok {
		return result, fmt.Errorf("%s\ncould not build %s: %v", output[max(0, len(output)-4000):], target, err)
	}
	return result, nil
}

// findSources updates the contents of needed.json with the sources that conversions need.
func findSources(known map[string]json.RawMessage, names []string, elements map[string]json.RawMessage, command []string) error {
	var needed map[string][]string
	if err := json.Unmarshal(known["needed"], &needed); err != nil {
		return err
	}
	sources, configureSources, later := map[string][]string{}, map[string][]string{}, map[string][]string{}
	for key, value := range map[string]*map[string][]string{"configure_sources": &configureSources, "needed_later": &later, "sources": &sources} {
		if data := known[key]; data != nil {
			if err := json.Unmarshal(data, value); err != nil {
				return err
			}
		}
	}
	for _, name := range names {
		if elements[name] == nil {
			return fmt.Errorf("there is no element %s", name)
		}
		directory := strings.ReplaceAll(strings.TrimSuffix(name, ".bst"), ":", "/")
		found, err := build(command, "@requested_sdk//"+directory+":"+path.Base(directory))
		if err != nil {
			return err
		}
		fmt.Printf("%s needs %d files or patterns, of which %d were known\n", name, len(found.Sources[name]), len(sources[name]))
		fmt.Printf("%s needs %d to configure it, of which %d were known\n", name, len(found.ConfigureSources[name]), len(configureSources[name]))
		for _, attempt := range found.Attempts[name] {
			fmt.Println("  it took another attempt after", attempt)
		}
		for _, step := range found.Times[name] {
			fmt.Println("  slow:", step)
		}
		sources[name], configureSources[name] = found.Sources[name], found.ConfigureSources[name]
		if _, ok := needed[name]; !ok {
			fmt.Printf("%s needs %s\n", name, strings.Join(found.Needed[name], ", "))
			// Nothing is an empty list rather than null, which rules can't read.
			needed[name] = append([]string{}, found.Needed[name]...)
			later[name] = found.NeededLater[name]
		}
	}
	isObsolete := func(name string, files []string) bool { return elements[name] == nil || len(files) == 0 }
	maps.DeleteFunc(sources, isObsolete)
	maps.DeleteFunc(configureSources, isObsolete)
	maps.DeleteFunc(later, isObsolete)
	var err, configureErr, neededErr, laterErr error
	known["sources"], err = json.Marshal(sources)
	known["configure_sources"], configureErr = json.Marshal(configureSources)
	known["needed"], neededErr = json.Marshal(needed)
	known["needed_later"], laterErr = json.Marshal(later)
	return errors.Join(err, configureErr, neededErr, laterErr)
}

func run(directory string, sourcesOf, command []string) error {
	var known map[string]json.RawMessage
	var project struct {
		Elements map[string]json.RawMessage `json:"elements"`
	}
	if err := errors.Join(pyjson.ReadFile(directory+"/needed.json", &known), pyjson.ReadFile(directory+"/elements.json", &project)); err != nil {
		return err
	}
	if len(sourcesOf) > 0 {
		if err := findSources(known, sourcesOf, project.Elements, command); err != nil {
			return err
		}
		return write(directory, known)
	}
	found, differences := map[string][]string{}, map[string][]string{}
	for i := range parts {
		target := fmt.Sprintf("@needed_%d//:needed", i)
		part, err := build(command, target)
		if err != nil {
			return err
		}
		maps.Copy(found, part.Needed)
		maps.Copy(differences, part.Differences)
	}
	count, changed, err := merge(known, found, project.Elements)
	if err != nil {
		return err
	}
	if err := write(directory, known); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(differences)) {
		fmt.Printf("The interface of %s differs: %s\n", name, strings.Join(differences[name], " "))
	}
	fmt.Printf("%d elements, of which %d changed\n", count, changed)
	return nil
}

func write(directory string, known map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(known, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(directory+"/needed.json", append(data, '\n'), 0o644)
}

func main() {
	var sourcesOf []string
	flag.Func("sources", "an element to update the needed sources of (repeatable)", func(name string) error {
		sourcesOf = append(sourcesOf, name)
		return nil
	})
	flag.Parse()
	if flag.NArg() < 1 {
		fmt.Fprintf(os.Stderr, "usage: %s [-sources <element>]... <directory of needed.json and elements.json> [<command>...]\n", os.Args[0])
		os.Exit(2)
	}
	command := flag.Args()[1:]
	if len(command) == 0 {
		command = []string{"bonanza_bazel", "build"}
	}
	if err := run(flag.Arg(0), sourcesOf, command); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
