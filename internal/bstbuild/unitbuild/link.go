package unitbuild

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/assemble"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// LinkInputs are the outputs of the other steps, and what these started with.
type LinkInputs struct {
	Units string
	// Interface is that of the element.
	Interface string
	// Installed has sources that get installed.
	Installed string
	// Libraries has those of other elements.
	Libraries string
	// Objects has the output of each group.
	Objects []string
	// Crates has the output of each group, by round.
	Crates [][]string
	// Programs has those that the element itself built before, by their identifier.
	Programs string
	// Earlier has the objects that it compiled for these, like Objects.
	Earlier []string
}

type linker struct {
	*box
	units    string
	programs string
	recipes  map[string]*units.Recipe
	index    *units.Index
	// created has the paths outside of the sandbox of what recipes yield.
	created map[string]string
	// maps has those of what the linker describes these in, by the same identifiers.
	maps map[string]string
	// archives has the paths of those that this created, by what these consist of. All
	// compilers of GCC are linked with the same large one.
	archives map[string]string
	// placed tells what is at a path in the sandbox, for as far as this put it there.
	placed map[string]string
	count  int
}

func newLinker(directory string) *linker {
	return &linker{
		units:    directory,
		created:  map[string]string{},
		maps:     map[string]string{},
		archives: map[string]string{},
		placed:   map[string]string{},
	}
}

// maximumFailures is after how many linking stops.
const maximumFailures = 10

// Link links everything that the element installs, and creates its artifact.
func Link(s *actionbox.Sandbox, root, rootfs string, in *LinkInputs, output string) error {
	l := newLinker(in.Units)
	l.programs = in.Programs
	var err error
	if l.index, err = units.LoadIndex(in.Units); err != nil {
		return err
	}
	if l.recipes, err = units.LoadRecipes(in.Units); err != nil {
		return err
	}
	if l.box, err = newBox(s, root, rootfs); err != nil {
		return err
	}
	defer l.remove()
	if err := l.stageLibraries(in.Libraries); err != nil {
		return err
	}
	for id, r := range l.recipes {
		if r.Compiler == "" {
			continue
		}
		l.created[id] = in.Objects[groupOf(id, len(in.Objects))] + "/" + id + ".o"
	}
	if err := l.addCrates(in.Crates); err != nil {
		return err
	}
	if err := l.addEarlier(in); err != nil {
		return err
	}
	built := map[string]string{}
	var failures []error
	for _, name := range artifact.SortedKeys(l.index.Installed) {
		file := l.index.Installed[name]
		if file.Source != "" {
			built[name] = in.Installed + "/" + file.Source
			continue
		}
		if built[name], err = l.install(&file); err == nil && file.Outline {
			err = l.outline(&file, built[name])
		}
		if err != nil {
			// Others tend to fail for other reasons, and it takes long to get here.
			if failures = append(failures, fmt.Errorf("%s: %w", name, err)); len(failures) == maximumFailures {
				break
			}
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	records, err := l.correctRecords(in.Interface)
	if err != nil {
		return err
	}
	maps.Copy(built, records)
	return assemble.Assemble(in.Interface, built, output)
}

// addEarlier adds what the element created for its conversion.
func (l *linker) addEarlier(in *LinkInputs) error {
	for _, directory := range in.Earlier {
		if err := files.Visit(directory, func(name string, _ fs.DirEntry) error {
			if id, ok := strings.CutSuffix(name, ".o"); ok {
				l.created[id] = directory + "/" + name
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return files.Visit(in.Programs, func(id string, _ fs.DirEntry) error {
		l.created[id] = in.Programs + "/" + id
		return nil
	})
}

// addCrates adds the outputs of crates that something else than another one uses.
func (l *linker) addCrates(outputs [][]string) error {
	var s *schedule
	for id, r := range l.recipes {
		if r.Part == "" || r.Part == units.PartMap {
			continue
		}
		if len(outputs) == 0 {
			return errors.New("the element has crates, but no actions for these")
		}
		if s == nil {
			s = newSchedule(l.recipes, len(outputs), len(outputs[0]))
		}
		crate := s.uses(r)[0]
		at := s.positions[crate]
		l.created[id] = outputs[at.round][at.group] + "/" + crate + "/" + r.Part
	}
	return nil
}

func (l *linker) stageLibraries(directory string) error {
	if err := l.overlay(directory + "/root"); err != nil {
		return err
	}
	var links map[string]string
	if err := pyjson.ReadFile(directory+"/links.json", &links); err != nil {
		return err
	}
	for name, target := range links {
		full, err := l.replace(name)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, full); err != nil {
			return err
		}
	}
	return nil
}

// new returns the name of another output.
func (l *linker) new(suffix string) string {
	l.count++
	return fmt.Sprintf("%d%s", l.count, suffix)
}

func (l *linker) recipeOf(i *units.Input) *units.Recipe {
	for _, id := range i.Recipes {
		if r := l.recipes[id]; r != nil {
			return r
		}
	}
	for _, m := range i.Members {
		if r := l.recipeOf(m); r != nil {
			return r
		}
	}
	return nil
}

// driver returns a recipe whose compiler driver tells which other programs to use.
func (l *linker) driver(i *units.Input) (*units.Recipe, error) {
	if r := l.recipeOf(i); r != nil {
		return r, nil
	}
	// It got created before. Any other one then does, but one of the element may not know
	// where these programs are.
	for _, id := range artifact.SortedKeys(l.recipes) {
		if r := l.recipes[id]; len(r.Programs) == 0 {
			return r, nil
		}
	}
	return nil, fmt.Errorf("nothing compiles any of %s", i.Path)
}

// install returns the path of what gets installed, given what it consists of.
func (l *linker) install(file *units.Installed) (string, error) {
	paths, err := l.create(file.Input)
	if err != nil {
		return "", err
	}
	if len(paths) > 1 {
		merged, err := l.merge(file.Input, paths)
		if err != nil {
			return "", err
		}
		paths = []string{merged}
	}
	if len(paths) == 0 {
		return "", errors.New("doesn't consist of anything")
	}
	name := l.new("")
	if err := files.CopyContents(paths[0], l.output(name)); err != nil {
		return "", err
	}
	if file.Runpath != nil {
		data, err := os.ReadFile(l.output(name))
		if err == nil {
			data, err = file.Runpath.Apply(data)
		}
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(l.output(name), data, 0o644); err != nil {
			return "", err
		}
	}
	if len(file.Strip) == 0 {
		return l.output(name), nil
	}
	r, err := l.driver(file.Input)
	if err != nil {
		return "", err
	}
	strip, err := l.tool(r.Driver, r.Environment, "strip")
	if err != nil {
		return "", err
	}
	_, err = l.run("/", r.Environment, slices.Concat([]string{strip, "--enable-deterministic-archives"}, file.Strip, []string{outputs + "/" + name})...)
	return l.output(name), err
}

// outline replaces something by an outline of it, if that is possible.
func (l *linker) outline(file *units.Installed, name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if r := l.recipes[file.Input.Recipes[0]]; r != nil && r.Part == units.PartMap {
		data = binaries.OutlineMap(data)
	} else if data, err = binaries.Outline(data); err != nil {
		// The actual one has the same names.
		return nil
	}
	return os.WriteFile(name, data, 0o644)
}

// create returns the paths outside of the sandbox of what an input consists of. An object
// that others got merged into is several.
func (l *linker) create(i *units.Input) ([]string, error) {
	switch {
	case i.Contents != "":
		return []string{l.units + "/contents/" + i.Contents}, nil
	case i.Archive:
		name, err := l.archive(i)
		return []string{name}, err
	}
	var result []string
	for _, id := range i.Recipes {
		if err := l.createOne(id); err != nil {
			return nil, err
		}
		result = append(result, l.created[id])
	}
	return result, nil
}

func (l *linker) createOne(id string) error {
	if l.created[id] != "" {
		return nil
	}
	r := l.recipes[id]
	if r == nil || r.Part != units.PartMap {
		name, err := l.link(id, r)
		if err != nil {
			return err
		}
		l.created[id] = name
		return nil
	}
	described := r.Inputs[0].Recipes[0]
	if err := l.createOne(described); err != nil {
		return err
	}
	if l.created[id] = l.maps[described]; l.created[id] == "" {
		return errors.New("the linker didn't describe this")
	}
	return nil
}

// merge returns the path of the object that the original link would create of others.
func (l *linker) merge(i *units.Input, paths []string) (string, error) {
	r, err := l.driver(i)
	if err != nil {
		return "", err
	}
	if err := l.placePrograms(r); err != nil {
		return "", err
	}
	program, err := l.tool(r.Driver, r.Environment, "ld")
	if err != nil {
		return "", err
	}
	machine, err := binaries.LinkerMachine(paths[0])
	if err != nil {
		return "", err
	}
	output, directory := l.new(".o"), l.new("-parts")
	command := []string{program, "-m", machine, "-r", "-o", outputs + "/" + output}
	for part, from := range paths {
		name := fmt.Sprintf("%s/%d.o", directory, part)
		if err := share(from, l.output(name)); err != nil {
			return "", err
		}
		command = append(command, outputs+"/"+name)
	}
	if _, err := l.run("/", r.Environment, command...); err != nil {
		return "", err
	}
	return l.output(output), os.RemoveAll(l.output(directory))
}

// archive creates one with the names that members have. There can be several of the same.
func (l *linker) archive(i *units.Input) (string, error) {
	id, err := key(i)
	if err != nil || l.archives[id] != "" {
		return l.archives[id], err
	}
	r, err := l.driver(i)
	if err != nil {
		return "", err
	}
	// The element can have built the driver.
	if err := l.placePrograms(r); err != nil {
		return "", err
	}
	archiver, err := l.tool(r.Driver, r.Environment, "ar")
	if err != nil {
		return "", err
	}
	directory := l.new("-members")
	if err := os.Mkdir(l.output(directory), 0o755); err != nil {
		return "", err
	}
	var members []string
	for number, m := range i.Members {
		paths, err := l.create(m)
		if err != nil {
			return "", err
		}
		for part, from := range paths {
			member := fmt.Sprintf("%s/%d.%d/%s", directory, number, part, path.Base(m.Path))
			if err := share(from, l.output(member)); err != nil {
				return "", err
			}
			members = append(members, outputs+"/"+member)
		}
	}
	list, output := directory+"/list", l.new(".a")
	if err := os.WriteFile(l.output(list), quoteList(members), 0o644); err != nil {
		return "", err
	}
	if _, err := l.run("/", r.Environment, archiver, "qcsD", outputs+"/"+output, "@"+outputs+"/"+list); err != nil {
		return "", err
	}
	l.archives[id] = l.output(output)
	return l.archives[id], os.RemoveAll(l.output(directory))
}

// share has a file be at another path too, for programs that only read it. Copies of all
// objects of a compiler take gigabytes.
func share(from, to string) error {
	if err := os.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	if info, err := os.Lstat(from); err == nil && info.Mode().IsRegular() && os.Link(from, to) == nil {
		return nil
	}
	// Such as when that is on another file system.
	return files.CopyContents(from, to)
}

// quoteList returns the contents of a file with arguments.
func quoteList(names []string) []byte {
	var result []byte
	for _, name := range names {
		for _, c := range []byte(name) {
			if c == ' ' || c == '\\' || c == '"' || c == '\'' || c == '\t' {
				result = append(result, '\\')
			}
			result = append(result, c)
		}
		result = append(result, '\n')
	}
	return result
}

// place has a file be at the path that it had during the build. If that is in use for
// another one, it returns another path. It adds the file with [share] or [files.CopyContents].
func (l *linker) place(from, name, key string, add func(from, to string) error) (string, error) {
	if l.placed[name] == key {
		return name, nil
	}
	if l.placed[name] != "" {
		name = outputs + "/" + l.new("-other") + "/" + path.Base(name)
	}
	l.placed[name] = key
	full, err := l.replace(name)
	if err != nil {
		return "", err
	}
	return name, add(from, full)
}

// placePrograms has those that a recipe runs be there, for as far as the element built these.
func (l *linker) placePrograms(r *units.Recipe) error {
	for name, program := range r.Programs {
		source, err := programFile(l.units, l.programs, program)
		if err != nil {
			return err
		}
		id, err := key(program)
		if err != nil {
			return err
		}
		if _, err := l.place(source, name, id, files.CopyContents); err != nil {
			return err
		}
	}
	// This changes their mode, so these are copies.
	return l.makeExecutable(r)
}

func key(i *units.Input) (string, error) {
	data, err := json.Marshal(i)
	return units.Digest(data), err
}

// link creates what a recipe is for, with its inputs at their original paths.
func (l *linker) link(id string, r *units.Recipe) (string, error) {
	if r == nil || r.Linker == "" {
		return "", errors.New("there is no recipe")
	}
	if err := l.directories([]string{r.Directory}); err != nil {
		return "", err
	}
	args := slices.Clone(r.Args)
	following := map[int][]string{}
	for _, index := range slices.Sorted(maps.Keys(r.Inputs)) {
		i := r.Inputs[index]
		if i.IsExternal() {
			continue
		}
		paths, err := l.create(i)
		if err != nil {
			return "", err
		}
		id, err := key(i)
		if err != nil {
			return "", err
		}
		for part, from := range paths {
			original := i.Path
			if part > 0 {
				original = fmt.Sprintf("%s.%d.o", i.Path, part)
			}
			name, err := l.place(from, original, fmt.Sprint(id, part), share)
			switch {
			case err != nil:
				return "", err
			case part > 0:
				following[index] = append(following[index], name)
			case name != original:
				args[index] = name
			}
		}
	}
	if err := l.placePrograms(r); err != nil {
		return "", err
	}
	for name, digest := range r.Files {
		if _, err := l.place(l.units+"/contents/"+digest, name, digest, files.CopyContents); err != nil {
			return "", err
		}
	}
	output := l.new("")
	args[r.Output] = outputs + "/" + output
	if r.Map > 0 {
		name := l.new(".map")
		args[r.Map] += outputs + "/" + name
		l.maps[id] = l.output(name)
	}
	_, err := l.run(r.Directory, r.Environment, append([]string{r.Linker}, units.InsertAfter(args, following)...)...)
	return l.output(output), err
}
