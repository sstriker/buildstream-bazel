// Command update-needed updates needed.json of a project, after a build of all its elements.
//
//	update-needed <directory of needed.json and elements.json> [<command>...]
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
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// parts is the same as in bonanza/rules/extensions.bzl.
const parts = 8

// findings is what the error of a needed_elements() has.
type findings struct {
	Needed      map[string][]string `json:"needed"`
	Differences map[string][]string `json:"differences"`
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

func run(directory string, command []string) error {
	var known map[string]json.RawMessage
	var project struct {
		Elements map[string]json.RawMessage `json:"elements"`
	}
	if err := errors.Join(pyjson.ReadFile(directory+"/needed.json", &known), pyjson.ReadFile(directory+"/elements.json", &project)); err != nil {
		return err
	}
	found, differences := map[string][]string{}, map[string][]string{}
	for i := range parts {
		target := fmt.Sprintf("@needed_%d//:needed", i)
		// This always fails.
		output, err := exec.Command(command[0], append(slices.Clone(command[1:]), target)...).CombinedOutput()
		part, ok := parse(output)
		if !ok {
			return fmt.Errorf("%s\ncould not build %s: %v", output[max(0, len(output)-4000):], target, err)
		}
		maps.Copy(found, part.Needed)
		maps.Copy(differences, part.Differences)
	}
	count, changed, err := merge(known, found, project.Elements)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(known, "", " ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(directory+"/needed.json", append(data, '\n'), 0o644); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(differences)) {
		fmt.Printf("The interface of %s differs: %s\n", name, strings.Join(differences[name], " "))
	}
	fmt.Printf("%d elements, of which %d changed\n", count, changed)
	return nil
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "usage: %s <directory of needed.json and elements.json> [<command>...]\n", os.Args[0])
		os.Exit(2)
	}
	command := os.Args[2:]
	if len(command) == 0 {
		command = []string{"bonanza_bazel", "build"}
	}
	if err := run(os.Args[1], command); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
