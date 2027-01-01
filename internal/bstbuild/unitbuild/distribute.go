// Package unitbuild creates the artifact of an element from its units: see the package units.
//
// It does so in several steps, that are separate actions. [Distribute] divides what needs to
// be compiled over groups, of which each only gets the files that it uses. [Compile] compiles
// those of one group. [Libraries] selects what linking needs from other elements. [Link] then
// links everything, and replaces the placeholders of the interface. An edit of a source
// therefore compiles the groups that use that file, and links if this changes any object.
package unitbuild

import (
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Inputs are what the units of an element refer to.
type Inputs struct {
	// Units is the directory that has them.
	Units string
	// Sources has the sources of the element, with their contents.
	Sources string
	// Artifacts has those of other elements, or their interfaces, by name.
	Artifacts map[string]*artifact.Artifact
	// Staged has the names of elements that other actions have in their sandbox anyway.
	Staged map[string]bool
	// Programs has those that the element itself built before, by their identifier.
	Programs string
	// Earlier has other units, of which objects exist already.
	Earlier []string
	index   *units.Index
	// added has where files first got copied to.
	added map[string]string
}

func (in *Inputs) load() error {
	if in.index != nil {
		return nil
	}
	var err error
	in.index, err = units.LoadIndex(in.Units)
	return err
}

// find returns the path of a file that recipes refer to. It is empty if it is there anyway.
func (in *Inputs) find(name string) (string, error) {
	file, ok := in.index.Files[name]
	switch {
	case !ok:
		return "", fmt.Errorf("nothing tells where %s is from", name)
	case file.Source != "":
		return in.Sources + "/" + file.Source, nil
	case file.Generated != "":
		return in.Units + "/generated/" + file.Generated, nil
	case file.Contents != "":
		return in.Units + "/contents/" + file.Contents, nil
	case in.Staged[file.Element]:
		return "", nil
	}
	a := in.Artifacts[file.Element]
	if a == nil {
		return "", fmt.Errorf("%s is from %s, which isn't an input", name, file.Element)
	}
	if a.Interface != nil && a.Interface.Placeholders[file.Path] != "" {
		return "", fmt.Errorf("%s is a placeholder", name)
	}
	return a.Path + "/files/" + file.Path, nil
}

// groupOf returns which group compiles an object. It only depends on the object itself, so
// that others remain in the same group if some get added or removed.
func groupOf(id string, count int) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return int(h.Sum32() % uint32(count))
}

// Distribute divides what needs to be compiled over directories. Each only has what this
// takes, so an edit just affects the ones that use the edited file:
//
//	recipes/<id>.json
//	modules/<id>.json  the same for modules that these import
//	root/<path>        files of the sandbox, other than those of the elements that are in it
//	directories.json   directories that have to exist in addition
//
// Another directory gets sources that the element installs without compiling them.
func Distribute(in *Inputs, installed string, groups []string) error {
	if err := in.load(); err != nil {
		return err
	}
	recipes, err := units.LoadRecipes(in.Units)
	if err != nil {
		return err
	}
	directories := make([]map[string]bool, len(groups))
	for i, group := range groups {
		directories[i] = map[string]bool{}
		if err := errors.Join(os.MkdirAll(group+"/recipes", 0o755), os.MkdirAll(group+"/root", 0o755)); err != nil {
			return err
		}
	}
	for _, id := range artifact.SortedKeys(recipes) {
		r := recipes[id]
		if r.Compiler == "" || slices.ContainsFunc(in.Earlier, func(other string) bool { return artifact.Exists(other + "/recipes/" + id + ".json") }) {
			continue
		}
		i := groupOf(id, len(groups))
		if err := in.addTo(groups[i], "recipes", id, r, directories[i]); err != nil {
			return err
		}
		for _, module := range r.Modules {
			if err := in.addTo(groups[i], modules, module, recipes[module], directories[i]); err != nil {
				return err
			}
		}
	}
	for i, group := range groups {
		if err := pyjson.WriteFile(group+"/directories.json", artifact.SortedKeys(directories[i])); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(installed, 0o755); err != nil {
		return err
	}
	for _, file := range in.index.Installed {
		if file.Source == "" {
			continue
		}
		if err := files.CopyContents(in.Sources+"/"+file.Source, installed+"/"+file.Source); err != nil {
			return err
		}
	}
	return nil
}

// modules is the directory of a group for recipes that others import the output of.
const modules = "modules"

func (in *Inputs) addTo(group, kind, id string, r *units.Recipe, directories map[string]bool) error {
	directories[r.Directory] = true
	if err := files.CopyContents(in.Units+"/recipes/"+id+".json", group+"/"+kind+"/"+id+".json"); err != nil {
		return err
	}
	for _, name := range append([]string{r.Source}, in.index.Headers[r.Headers]...) {
		if directory, ok := strings.CutSuffix(name, "/"); ok {
			directories[directory] = true
			continue
		}
		source, err := in.find(name)
		if err != nil {
			return err
		}
		if source == "" {
			continue
		}
		if err := in.add(source, group+"/root"+name); err != nil {
			return err
		}
	}
	for name, program := range r.Programs {
		source, err := programFile(in.Units, in.Programs, program)
		if err != nil {
			return err
		}
		if err := in.add(source, group+"/root"+name); err != nil {
			return err
		}
	}
	return nil
}

// add has a group have a file. Groups share those that several have, such as a compiler, which
// takes hundreds of megabytes.
func (in *Inputs) add(source, target string) error {
	if artifact.Exists(target) {
		return nil
	}
	if first := in.added[source]; first != "" {
		if err := os.MkdirAll(path.Dir(target), 0o755); err != nil {
			return err
		}
		if os.Link(first, target) == nil {
			return nil
		}
	}
	if in.added == nil {
		in.added = map[string]string{}
	}
	in.added[source] = target
	return files.CopyContents(source, target)
}

// programFile returns the path of a program or script of the element that a recipe runs.
func programFile(directory, programs string, program *units.Input) (string, error) {
	if program.Contents != "" {
		return directory + "/contents/" + program.Contents, nil
	}
	if len(program.Recipes) != 1 || !artifact.Exists(programs+"/"+program.Recipes[0]) {
		return "", fmt.Errorf("the element uses %s to compile, so has to be in the list of those that run their own programs", program.Path)
	}
	return programs + "/" + program.Recipes[0], nil
}
