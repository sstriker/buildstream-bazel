package dryrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// A project like GCC builds its libraries with the compiler that it just built. The stand-in
// could compile that in passing, as it does for small programs that generate code, but then
// one action would compile nearly everything. So there are two dry runs instead. The first
// one goes on without the program for as far as it can. Its result is an artifact that has
// all that the project linked by then. The second one gets that.

// ownPrograms is where that artifact has them.
const ownPrograms = "programs"

// stagePrograms gives the stand-in those that there are, or has it ask for these.
func (d *dryRun) stagePrograms(environment map[string]string) error {
	programs := d.Options.Programs
	if programs == nil {
		return nil
	}
	if programs.Identifiers == "" {
		// Make then builds what doesn't depend on anything that failed.
		environment["MAKEFLAGS"] = strings.TrimSpace("-k " + environment["MAKEFLAGS"])
		return os.WriteFile(d.Directory+"/ask", nil, 0o644)
	}
	var identifiers map[string]string
	if err := pyjson.ReadFile(programs.Identifiers, &identifiers); err != nil {
		return err
	}
	for recipe, id := range identifiers {
		if err := files.Copy(programs.Directory+"/"+id, d.Directory+"/programs/"+recipe); err != nil {
			return err
		}
	}
	return nil
}

// convertPrograms writes the units of all that the element linked, if it needs any of that.
func (d *dryRun) convertPrograms() (bool, error) {
	needed, err := lines(d.Directory + "/state/needed_programs")
	if err != nil || len(needed) == 0 {
		return false, err
	}
	linked, err := d.linkedPrograms()
	if err != nil {
		return false, err
	}
	writer, err := d.newWriter()
	if err != nil {
		return false, err
	}
	identifiers := map[string]string{}
	if err := os.MkdirAll(d.Output+"/interface/files/"+ownPrograms, 0o755); err != nil {
		return false, err
	}
	result := &introspect.Interface{Directory: d.Output + "/interface", Placeholders: map[string]string{}}
	for _, recipe := range linked {
		id, err := writer.AddProgram(ownPrograms, recipe)
		if err != nil {
			if slices.Contains(needed, recipe) {
				return false, err
			}
			// Such as one that a test deleted the objects of.
			d.Log("This won't have the output of %s: %v", recipe, err)
			continue
		}
		identifiers[recipe] = id
		name := ownPrograms + "/" + id
		result.Placeholders[name] = "file"
		if err := files.WriteProgram(result.Directory+"/files/"+name, ""); err != nil {
			return false, err
		}
	}
	for _, recipe := range needed {
		if identifiers[recipe] == "" {
			return false, fmt.Errorf("the build runs the output of %s, which isn't a program", recipe)
		}
	}
	return true, errors.Join(
		writer.Close(),
		pyjson.WriteFile(d.Output+"/programs.json", identifiers),
		pyjson.WriteFile(result.Directory+"/tree.json", map[string]any{"directories": []string{}, "links": map[string]string{}}),
		pyjson.WriteFile(result.Directory+"/public.json", map[string]any{}),
		result.Write(nil),
	)
}

// linkedPrograms returns the recipes of programs and libraries, other than those that the
// stand-in compiled itself.
func (d *dryRun) linkedPrograms() ([]string, error) {
	result := map[string]bool{}
	directory := d.Directory + "/state/recipes"
	err := files.Visit(directory, func(name string, _ fs.DirEntry) error {
		data, err := os.ReadFile(directory + "/" + name)
		if err != nil {
			return err
		}
		var r units.Recipe
		if err := json.Unmarshal(data, &r); err != nil {
			return err
		}
		if r.Linker != "" && !artifact.Exists(d.Directory+"/state/actual/"+name+"/marker.o") {
			result[name] = true
		}
		return nil
	})
	return slices.Sorted(maps.Keys(result)), err
}
