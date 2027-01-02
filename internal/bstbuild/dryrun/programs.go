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

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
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
// library. The first dry run then goes on as if these had nothing in them. Most of that only
// takes an outline of objects, with the names of sections and symbols. An edit of a source
// hardly ever changes these, so it doesn't repeat the second dry run.
//
// If what a build writes depends on such an outline, like which other files it compiles, it takes
// another dry run to find all that it needs. That one has what the first one found, and still
// goes on without the rest.

// Where that artifact has them.
const (
	ownPrograms = "programs"
	outlines    = "outlines"
)

// identifiers are those of what earlier dry runs found, by the ones in placeholders.
type identifiers struct {
	// Programs is what the artifact has, and Outlines what it has an outline of.
	Programs map[string]string `json:"programs"`
	Outlines map[string]string `json:"outlines"`
	// Objects is all that got compiled for these.
	Objects map[string]string `json:"objects"`
}

// known returns those of which the actual output is there.
func (i *identifiers) known() map[string]string {
	result := maps.Clone(i.Objects)
	maps.Copy(result, i.Programs)
	return result
}

// stagePrograms gives the stand-in those that there are, and may have it ask for others.
func (d *dryRun) stagePrograms() error {
	programs := d.Options.Programs
	if programs == nil {
		return nil
	}
	if programs.Asks {
		if err := os.WriteFile(d.Directory+"/ask", nil, 0o644); err != nil {
			return err
		}
	}
	found, err := d.earlierPrograms()
	if err != nil {
		return err
	}
	for directory, ids := range map[string]map[string]string{ownPrograms: found.Programs, outlines: found.Outlines} {
		for recipe, id := range ids {
			if err := files.Copy(programs.Directory+"/"+directory+"/"+id, d.Directory+"/"+directory+"/"+recipe); err != nil {
				return err
			}
		}
	}
	return nil
}

// earlierPrograms returns what earlier dry runs found.
func (d *dryRun) earlierPrograms() (*identifiers, error) {
	found := &identifiers{Programs: map[string]string{}, Outlines: map[string]string{}, Objects: map[string]string{}}
	if d.Options.Programs == nil || d.Options.Programs.Identifiers == "" {
		return found, nil
	}
	return found, pyjson.ReadFile(d.Options.Programs.Identifiers, found)
}

// inspectors is where programs are that the stand-in takes the place of for this. These may
// be there for several machines, and next to a compiler that isn't in /usr.
var inspectors = []string{"/*/bin", "/*/*/bin"}

// inspector matches their names.
var inspector = regexp.MustCompile(`^(.+-)?(nm|objdump|readelf)$`)

func isInspector(name string) bool {
	return inspector.MatchString(name) && !strings.HasSuffix(name, "gcc-nm")
}

// changer matches the names of those that change objects.
var changer = regexp.MustCompile(`^(.+-)?objcopy$`)

// inspectorDirectories returns the directories below a root that could have inspectors, other
// than those of the element.
func inspectorDirectories(root string, own ...string) ([]string, error) {
	result := map[string]bool{}
	for _, pattern := range inspectors {
		found, err := filepath.Glob(root + pattern)
		if err != nil {
			return nil, err
		}
		for _, full := range found {
			name := strings.TrimPrefix(full, root)
			if !slices.ContainsFunc(own, func(o string) bool { return strings.HasPrefix(name, o+"/") }) {
				result[artifact.Follow(root, name)] = true
			}
		}
	}
	return artifact.SortedKeys(result), nil
}

func (d *dryRun) stageInspectors() error {
	directories, err := inspectorDirectories(d.Stage.Root, d.Element.BuildRoot, d.Element.InstallRoot, bstbuild.Tracked)
	if err != nil {
		return err
	}
	for _, directory := range directories {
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
	needed, inspected, err := d.asked()
	if err != nil || len(needed)+len(inspected) == 0 {
		return false, err
	}
	needsPrograms, err := d.needsPrograms(needed)
	return !needsPrograms, err
}

// asked returns the recipes that the stand-in needs the output of, and those that it just needs
// an outline of.
func (d *dryRun) asked() (needed, inspected []string, err error) {
	needed, err = lines(d.Directory + "/state/needed_programs")
	if err != nil {
		return nil, nil, err
	}
	inspected, err = lines(d.Directory + "/state/inspected")
	return needed, slices.DeleteFunc(inspected, func(name string) bool { return slices.Contains(needed, name) }), err
}

func (d *dryRun) stored(recipe string) (*units.Recipe, error) {
	var r units.Recipe
	data, err := os.ReadFile(d.Directory + "/state/recipes/" + recipe)
	if err != nil {
		return nil, err
	}
	return &r, json.Unmarshal(data, &r)
}

// convertPrograms writes the units of all that the element linked, if it needs any of that. If
// this isn't the first dry run, these are in addition to the ones that it got.
func (d *dryRun) convertPrograms() (bool, error) {
	if d.Options.Programs == nil || !d.Options.Programs.Asks {
		return false, nil
	}
	earlier, err := d.earlierPrograms()
	if err != nil {
		return false, err
	}
	needed, inspected, err := d.asked()
	if err != nil || len(needed)+len(inspected)+len(earlier.Programs)+len(earlier.Outlines) == 0 {
		return false, err
	}
	needsPrograms, err := d.needsPrograms(needed)
	if err != nil {
		return false, err
	}
	if err := d.writeUnfinished(inspected); err != nil {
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
	writer.Known = earlier.known()
	wanted = sliceutil.SortedUnique(append(artifact.SortedKeys(earlier.Programs), wanted...))
	inspected = sliceutil.SortedUnique(append(artifact.SortedKeys(earlier.Outlines), inspected...))
	found := &identifiers{Programs: map[string]string{}, Outlines: map[string]string{}, Objects: earlier.Objects}
	result := &introspect.Interface{Directory: d.Output + "/interface", Placeholders: map[string]string{}}
	for _, recipe := range wanted {
		err := d.addProgram(writer, result, ownPrograms, recipe, found.Programs)
		if err != nil {
			if slices.Contains(needed, recipe) {
				return false, err
			}
			// Such as one that a test deleted the objects of.
			d.Log("This won't have the output of %s: %v", recipe, err)
		}
	}
	for _, recipe := range inspected {
		if found.Programs[recipe] != "" {
			continue
		}
		if err := d.addProgram(writer, result, outlines, recipe, found.Outlines); err != nil {
			return false, err
		}
	}
	maps.Copy(found.Objects, writer.Compiled())
	return true, errors.Join(
		writer.Close(),
		pyjson.WriteFile(d.Output+"/programs.json", map[string]map[string]string{"programs": found.Programs, "outlines": found.Outlines, "objects": found.Objects}),
		pyjson.WriteFile(result.Directory+"/tree.json", map[string]any{"directories": []string{}, "links": map[string]string{}}),
		pyjson.WriteFile(result.Directory+"/public.json", map[string]any{}),
		result.Write(nil),
	)
}

// addProgram adds what a recipe creates to a directory of the artifact.
func (d *dryRun) addProgram(writer *units.Writer, result *introspect.Interface, directory, recipe string, ids map[string]string) error {
	id, err := writer.AddProgram(directory, recipe, directory == outlines)
	if err != nil {
		return err
	}
	ids[recipe] = id
	name := directory + "/" + id
	result.Placeholders[name] = "file"
	return errors.Join(
		os.MkdirAll(result.Directory+"/files/"+directory, 0o755),
		files.WriteProgram(result.Directory+"/files/"+name, ""),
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
