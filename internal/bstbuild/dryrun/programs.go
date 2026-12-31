package dryrun

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// A project like GCC builds its libraries with the compiler that it just built. The stand-in
// could compile that in passing, as it does for small programs that generate code, but then
// one action would compile nearly everything. So there are two dry runs instead. The first
// one goes on without the program for as far as it can. Its result is an artifact that has
// all that the project linked by then. The second one gets that.
//
// The same goes for programs that tell what is in objects, like nm, and for what the linker
// describes its output in, if the build does something with that. That's the case for the C
// library. The first dry run then goes on as if these had nothing in them.

// ownPrograms is where that artifact has them.
const ownPrograms = "programs"

// stagePrograms gives the stand-in those that there are, or has it ask for these.
func (d *dryRun) stagePrograms() error {
	programs := d.Options.Programs
	if programs == nil {
		return nil
	}
	if programs.Identifiers == "" {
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

// inspectors is where programs are that the stand-in takes the place of for this. These may
// be there for several machines.
var inspectors = []string{"/usr/bin", "/usr/*/bin"}

// inspector matches their names.
var inspector = regexp.MustCompile(`^(.+-)?(nm|objdump|readelf)$`)

func isInspector(name string) bool {
	return inspector.MatchString(name) && !strings.HasSuffix(name, "gcc-nm")
}

// changer matches the names of those that change objects.
var changer = regexp.MustCompile(`^(.+-)?objcopy$`)

func (d *dryRun) stageInspectors() error {
	directories := map[string]bool{}
	for _, pattern := range inspectors {
		found, err := filepath.Glob(d.Stage.Root + pattern)
		if err != nil {
			return err
		}
		for _, full := range found {
			directories[artifact.Follow(d.Stage.Root, strings.TrimPrefix(full, d.Stage.Root))] = true
		}
	}
	for _, directory := range artifact.SortedKeys(directories) {
		entries, err := os.ReadDir(d.Stage.Root + "/" + directory)
		if err != nil {
			return err
		}
		var names []string
		for _, e := range entries {
			if isInspector(e.Name()) || changer.MatchString(e.Name()) {
				names = append(names, e.Name())
			}
		}
		if _, err := d.replaceTools("/"+directory, names); err != nil {
			return err
		}
	}
	return nil
}

// needsPrograms returns whether the first dry run lacks a program that it would run.
func (d *dryRun) needsPrograms(needed []string) (bool, error) {
	for _, name := range needed {
		r, err := d.stored(name)
		if err != nil {
			return false, err
		}
		if r.Linker != "" && !r.Partial {
			return true, nil
		}
	}
	return false, nil
}

// goesOn returns whether to run other commands after one fails. That's the case if something
// has to tell what is in objects first, as the others may want that for more of them.
func (d *dryRun) goesOn() (bool, error) {
	needed, err := lines(d.Directory + "/state/needed_programs")
	if err != nil || len(needed) == 0 {
		return false, err
	}
	needsPrograms, err := d.needsPrograms(needed)
	return !needsPrograms, err
}

func (d *dryRun) stored(recipe string) (*units.Recipe, error) {
	var r units.Recipe
	data, err := os.ReadFile(d.Directory + "/state/recipes/" + recipe)
	if err != nil {
		return nil, err
	}
	return &r, json.Unmarshal(data, &r)
}

// convertPrograms writes the units of all that the element linked, if it needs any of that.
func (d *dryRun) convertPrograms() (bool, error) {
	needed, err := lines(d.Directory + "/state/needed_programs")
	if err != nil || len(needed) == 0 {
		return false, err
	}
	needsPrograms, err := d.needsPrograms(needed)
	if err != nil {
		return false, err
	}
	wanted := needed
	if needsPrograms {
		linked, err := d.linkedPrograms()
		if err != nil {
			return false, err
		}
		wanted = sliceutil.SortedUnique(append(linked, needed...))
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
	for _, recipe := range wanted {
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
		r, err := d.stored(name)
		if err != nil {
			return err
		}
		if r.Linker != "" && !r.Partial && !artifact.Exists(d.Directory+"/state/actual/"+name+"/marker.o") {
			result[name] = true
		}
		return nil
	})
	return slices.Sorted(maps.Keys(result)), err
}
