package unitbuild

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Crates need others to be compiled first, unlike objects. How many depend on each other in
// turn isn't known when actions get declared, so there is a fixed number of rounds of them.
// Each round has groups that don't need each other. If there aren't enough rounds, a group of
// the last one compiles crates in turn.

// position tells which group compiles a crate.
type position struct {
	round, group int
}

// schedule has the positions of crates, by their identifier.
type schedule struct {
	recipes   map[string]*units.Recipe
	positions map[string]position
	levels    map[string]int
}

// uses returns the crates that a recipe directly refers to.
func (s *schedule) uses(r *units.Recipe) []string {
	var result []string
	for _, i := range slices.Sorted(maps.Keys(r.Inputs)) {
		for _, id := range r.Inputs[i].Recipes {
			switch other := s.recipes[id]; {
			case other == nil:
			case other.Crate != nil:
				result = append(result, id)
			case other.Part != "":
				result = append(result, s.uses(other)...)
			}
		}
	}
	return result
}

// closure adds a crate and all that it uses to a set.
func (s *schedule) closure(id string, result map[string]bool) {
	if result[id] {
		return
	}
	result[id] = true
	for _, other := range s.uses(s.recipes[id]) {
		s.closure(other, result)
	}
}

func (s *schedule) level(id string) int {
	if level, known := s.levels[id]; known {
		return level
	}
	level := 0
	for _, other := range s.uses(s.recipes[id]) {
		level = max(level, s.level(other)+1)
	}
	s.levels[id] = level
	return level
}

func newSchedule(recipes map[string]*units.Recipe, rounds, groups int) *schedule {
	s := &schedule{recipes: recipes, positions: map[string]position{}, levels: map[string]int{}}
	// Crates of the last round that need each other are in the same group. This has another one
	// of these for each, or itself.
	parents := map[string]string{}
	var root func(id string) string
	root = func(id string) string {
		if parents[id] != id {
			return root(parents[id])
		}
		return id
	}
	var last []string
	for _, id := range artifact.SortedKeys(recipes) {
		switch {
		case recipes[id].Crate == nil:
		case s.level(id) < rounds-1:
			s.positions[id] = position{s.level(id), groupOf(id, groups)}
		default:
			last = append(last, id)
			parents[id] = id
		}
	}
	for _, id := range last {
		for _, other := range s.uses(recipes[id]) {
			if parents[other] != "" {
				a, b := root(id), root(other)
				parents[max(a, b)] = min(a, b)
			}
		}
	}
	for _, id := range last {
		s.positions[id] = position{rounds - 1, groupOf(root(id), groups)}
	}
	return s
}

// CrateInputs are what crates need in addition to Inputs.
type CrateInputs struct {
	// Objects has the outputs of Compile, and Libraries that of the function with that name.
	Objects   []string
	Libraries string
	// Crates has the outputs of CompileCrates, by round and group.
	Crates [][]string
	Rounds int
}

// Collect divides the crates of a round over directories, with all that compiling these takes:
//
//	crates.json       the identifiers of what to compile, in that order
//	recipes/, contents/   as units have these, for as far as this needs them
//	objects/<id>.o    what archives consist of
//	crates/<id>/      the outputs of other crates
//	root/, directories.json   as for objects
//	libraries/        the output of Libraries, if this links anything
func Collect(in *Inputs, others *CrateInputs, groups []string) error {
	if err := in.load(); err != nil {
		return err
	}
	recipes, err := units.LoadRecipes(in.Units)
	if err != nil {
		return err
	}
	c := &collector{Inputs: in, CrateInputs: others, schedule: newSchedule(recipes, others.Rounds, len(groups))}
	names := make([][]string, len(groups))
	for _, id := range artifact.SortedKeys(c.positions) {
		if at := c.positions[id]; at.round == len(others.Crates) {
			names[at.group] = append(names[at.group], id)
		}
	}
	for i, group := range groups {
		slices.SortStableFunc(names[i], func(a, b string) int { return c.level(a) - c.level(b) })
		if err := c.collect(group, names[i]); err != nil {
			return err
		}
	}
	return nil
}

type collector struct {
	*Inputs
	*CrateInputs
	*schedule
}

func (c *collector) collect(group string, names []string) error {
	if err := errors.Join(os.MkdirAll(group+"/root", 0o755), os.MkdirAll(group+"/recipes", 0o755)); err != nil {
		return err
	}
	directories, used, links := map[string]bool{}, map[string]bool{}, false
	for _, id := range names {
		r := c.recipes[id]
		if r.Crate.Links() {
			links = true
		}
		directories[r.Directory] = true
		if err := c.addTo(group, id, r, directories); err != nil {
			return err
		}
		c.closure(id, used)
	}
	for _, id := range artifact.SortedKeys(used) {
		for _, i := range c.recipes[id].Inputs {
			if err := c.addInput(group, i); err != nil {
				return err
			}
			// Such as a static library for an object of a crate.
			links = links || i.IsExternal()
		}
		for _, digest := range c.recipes[id].Files {
			if err := files.CopyContents(c.Units+"/contents/"+digest, group+"/contents/"+digest); err != nil {
				return err
			}
		}
		if slices.Contains(names, id) {
			continue
		}
		at := c.positions[id]
		if err := errors.Join(
			c.addRecipe(group, id),
			files.CopyTree(c.Crates[at.round][at.group]+"/"+id, group+"/crates/"+id),
		); err != nil {
			return err
		}
	}
	if links {
		if err := files.CopyTree(c.Libraries, group+"/libraries"); err != nil {
			return err
		}
	}
	return errors.Join(
		pyjson.WriteFile(group+"/directories.json", artifact.SortedKeys(directories)),
		pyjson.WriteFile(group+"/crates.json", append([]string{}, names...)),
	)
}

func (c *collector) addRecipe(group, id string) error {
	return files.CopyContents(c.Units+"/recipes/"+id+".json", group+"/recipes/"+id+".json")
}

// addInput adds what an input consists of, other than crates.
func (c *collector) addInput(group string, i *units.Input) error {
	if i.Contents != "" {
		return files.CopyContents(c.Units+"/contents/"+i.Contents, group+"/contents/"+i.Contents)
	}
	for _, id := range i.Recipes {
		r := c.recipes[id]
		if r == nil || r.Compiler == "" {
			if r != nil && (r.Crate != nil || r.Part != "") {
				continue
			}
			return fmt.Errorf("a crate uses %s, which isn't a crate, object or archive", i.Path)
		}
		object := c.Objects[groupOf(id, len(c.Objects))] + "/" + id + ".o"
		if err := errors.Join(c.addRecipe(group, id), files.CopyContents(object, group+"/objects/"+id+".o")); err != nil {
			return err
		}
	}
	for _, m := range i.Members {
		if err := c.addInput(group, m); err != nil {
			return err
		}
	}
	return nil
}

// CompileCrates compiles a group that Collect created. The outputs of each crate are in a
// directory with its identifier.
func CompileCrates(s *actionbox.Sandbox, root, rootfs, group, output string) error {
	var names []string
	if err := errors.Join(os.MkdirAll(output, 0o755), pyjson.ReadFile(group+"/crates.json", &names)); err != nil || len(names) == 0 {
		return err
	}
	l := &linker{units: group, created: map[string]string{}, placed: map[string]string{}}
	var err error
	if l.recipes, err = units.LoadRecipes(group); err != nil {
		return err
	}
	if l.box, err = newBox(s, root, rootfs); err != nil {
		return err
	}
	if artifact.Exists(group + "/libraries") {
		if err := l.stageLibraries(group + "/libraries"); err != nil {
			return err
		}
	}
	directories, err := readDirectories(group)
	if err := errors.Join(err, l.overlay(group+"/root"), l.directories(directories)); err != nil {
		return err
	}
	for id, r := range l.recipes {
		if r.Compiler != "" {
			l.created[id] = group + "/objects/" + id + ".o"
		}
	}
	if err := files.Visit(group+"/crates", func(name string, _ fs.DirEntry) error {
		r := l.recipes[path.Dir(name)]
		return l.copy(group+"/crates/"+name, r.OutputDirectory()+"/"+path.Base(name))
	}); err != nil {
		return err
	}
	compiled := schedule{recipes: l.recipes, levels: map[string]int{}}
	for len(names) > 0 {
		// Ones of the same level don't need each other.
		count := slices.IndexFunc(names, func(id string) bool { return compiled.level(id) != compiled.level(names[0]) })
		if count < 0 {
			count = len(names)
		}
		// The rest of this is not for use by several at a time.
		for _, id := range names[:count] {
			if err := l.prepareCrate(l.recipes[id]); err != nil {
				return err
			}
		}
		if err := parallel(names[:count], func(id string) error { return l.compileCrate(id, output) }); err != nil {
			return err
		}
		names = names[count:]
	}
	return nil
}

// prepareCrate has the libraries of the element itself be where the crate expects these.
func (l *linker) prepareCrate(r *units.Recipe) error {
	if err := l.directories([]string{r.OutputDirectory()}); err != nil {
		return err
	}
	for _, i := range r.Inputs {
		if !i.Archive && i.Contents == "" {
			continue
		}
		paths, err := l.create(i)
		if err != nil {
			return err
		}
		id, err := key(i)
		if err != nil {
			return err
		}
		if name, err := l.place(paths[0], i.Path, id); err != nil {
			return err
		} else if name != i.Path {
			return fmt.Errorf("several crates use a different %s", i.Path)
		}
	}
	for name, digest := range r.Files {
		if _, err := l.place(l.units+"/contents/"+digest, name, digest); err != nil {
			return err
		}
	}
	return nil
}

// compileCrate has rustc write to the original directory, as others may look for it there.
func (l *linker) compileCrate(id, output string) error {
	r := l.recipes[id]
	if _, err := l.run(r.Directory, r.Environment, append([]string{r.Crate.Rustc}, r.Args...)...); err != nil {
		return fmt.Errorf("%s: %w", r.Crate.Name, err)
	}
	for _, name := range r.Crate.Outputs {
		full, err := l.tree.Locate(r.OutputDirectory() + "/" + name)
		if err != nil {
			return err
		}
		if err := files.CopyContents(full, output+"/"+id+"/"+name); err != nil {
			return err
		}
	}
	return nil
}
