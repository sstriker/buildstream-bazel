package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// runPlaceholder replaces a program that is a placeholder, and runs it.
func (s *standIn) runPlaceholder(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	match := units.Markers.FindSubmatch(data)
	if match == nil {
		return fmt.Errorf("%s is not a placeholder", path)
	}
	if recorded, err := s.recordTest(path); recorded || err != nil {
		return err
	}
	if err := s.askFor(string(match[1]), maximumCompilations); err != nil {
		return err
	}
	libraries := map[string]string{}
	if err = s.compileFor(string(match[1])); err == nil {
		err = s.replaceFile(path, string(match[1]), libraries)
	}
	if err != nil {
		// The next attempt runs it, which most likely reads these.
		for _, a := range os.Args[1:] {
			if absolutePath, err := filepath.Abs(a); err == nil {
				_ = s.needSource(absolutePath)
			}
		}
		_ = appendLines(s.state("log"), err.Error())
		return fmt.Errorf("%s: %w", path, err)
	}
	// Libraries can be found by way of the path that is in the program, or by
	// one that depends on where this is after installation.
	variables := os.Environ()
	if len(libraries) > 0 {
		directories := map[string]bool{}
		for _, actual := range libraries {
			directories[filepath.Dir(actual)] = true
		}
		variables = withLibraryPath(variables, slices.Sorted(maps.Keys(directories)))
	}
	return syscall.Exec(path, os.Args, variables)
}

// compilations returns the recipes of all objects that some programs consist of,
// including those of the libraries that these use.
func (s *standIn) compilations(names ...string) (map[string]*units.Recipe, error) {
	result, seen := map[string]*units.Recipe{}, map[string]bool{}
	var visit func(name string) error
	var visitInput func(i *units.Input) error
	visitInput = func(i *units.Input) error {
		for _, name := range i.Recipes {
			if err := visit(name); err != nil {
				return err
			}
		}
		for _, m := range i.Members {
			if err := visitInput(m); err != nil {
				return err
			}
		}
		return nil
	}
	visit = func(name string) error {
		if seen[name] {
			return nil
		}
		seen[name] = true
		r, err := s.load(name)
		if err != nil || s.given(name, r) != "" {
			return err
		}
		if r.Compiler != "" || r.Crate != nil {
			result[name] = r
		}
		for _, i := range r.Inputs {
			if err := visitInput(i); err != nil {
				return err
			}
		}
		for _, module := range r.Modules {
			if err := visit(module); err != nil {
				return err
			}
		}
		return nil
	}
	for _, name := range names {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// compileFor compiles all that some programs consist of. It reports all sources that
// lack their contents at once, as the build has to start again if there are any.
func (s *standIn) compileFor(names ...string) error {
	recipes, err := s.compilations(names...)
	if err != nil {
		return err
	}
	maps.DeleteFunc(recipes, func(name string, _ *units.Recipe) bool { return s.isCreated(name) })
	var failures []error
	for _, r := range recipes {
		if r.Crate != nil {
			if err := s.needCrate(r); err != nil {
				failures = append(failures, err)
			}
		} else if err := s.needSource(r.Source); err != nil {
			failures = append(failures, err)
		} else if body, err := s.readCode(r.Source); err == nil && bytes.Contains(body, []byte(generatedMarker)) {
			failures = append(failures, fmt.Errorf("%s is the output of a stand-in", r.Source), s.needGenerated(body))
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	var group sync.WaitGroup
	limit := make(chan struct{}, runtime.NumCPU())
	results := make(chan error, len(recipes))
	for name := range recipes {
		group.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			_, err := s.create(name)
			results <- err
		})
	}
	group.Wait()
	close(results)
	for err := range results {
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

func withLibraryPath(variables, directories []string) []string {
	const name = "LD_LIBRARY_PATH="
	result := slices.Clone(variables)
	for i, v := range result {
		if value, ok := strings.CutPrefix(v, name); ok {
			result[i] = name + strings.Join(append([]string{value}, directories...), ":")
			return result
		}
	}
	return append(result, name+strings.Join(directories, ":"))
}

// replaceFile replaces a placeholder by the actual program or library, and does
// so for the libraries that it uses. It adds the paths of these to the given map.
func (s *standIn) replaceFile(path, name string, libraries map[string]string) error {
	actual, err := s.create(name)
	if err != nil {
		return err
	}
	r, err := s.load(name)
	if err != nil {
		return err
	}
	for _, i := range r.Inputs {
		if i.Archive || len(i.Recipes) != 1 {
			continue
		}
		used, err := s.load(i.Recipes[0])
		if err != nil {
			return err
		}
		if used.Linker == "" || used.Partial || libraries[i.Path] != "" {
			continue
		}
		if libraries[i.Path], err = s.create(i.Recipes[0]); err != nil {
			return err
		}
		if err := s.replaceFile(i.Path, i.Recipes[0], libraries); err != nil {
			return err
		}
	}
	return replaceContents(path, name, actual)
}

// replaceContents only does so if the file still is the given placeholder. It
// retains the modification time, as make would build what uses it once more.
func replaceContents(path, name, actual string) error {
	path, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if match := units.Markers.FindSubmatch(current); match == nil || string(match[1]) != name {
		return nil
	}
	data, err := os.ReadFile(actual)
	if err != nil {
		return err
	}
	temporary := filepath.Join(filepath.Dir(path), fmt.Sprintf(".stand-in-%d", os.Getpid()))
	defer os.Remove(temporary)
	if err := os.WriteFile(temporary, data, info.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Chtimes(temporary, info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// create returns the path of the actual file that a recipe is for. For an inspector that can be
// one that consists of outlines.
func (s *standIn) create(name string) (string, error) {
	r, err := s.load(name)
	if err != nil {
		return "", err
	}
	given := s.given(name, r)
	if s.outlined && !r.Partial && given == "" {
		actual := *s
		actual.outlined = false
		return actual.create(name)
	}
	if s.outlined && given != "" && r.Part == "" {
		// Inspectors only read it.
		return given, nil
	}
	directory := s.state("actual", name)
	if s.outlined {
		directory = s.state("outlined", name)
	}
	if r.Part == units.PartMap {
		if given != "" {
			return given, nil
		}
		created, err := s.create(r.Inputs[0].Recipes[0])
		return filepath.Join(filepath.Dir(created), units.PartMap), err
	}
	if r.Part != "" {
		created, err := s.create(r.Inputs[0].Recipes[0])
		return filepath.Join(created, r.Part), err
	}
	output := filepath.Join(directory, "object.o")
	if r.Crate != nil {
		output = filepath.Join(directory, "crate")
	} else if r.Linker != "" && !r.Partial {
		output = filepath.Join(directory, outputName(r))
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", err
	}
	lock, err := lockDirectory(directory)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if _, err := os.Stat(output); err == nil {
		return output, nil
	}
	temporary := filepath.Join(directory, "temporary")
	if given != "" {
		if err := linkProgram(given, temporary); err != nil {
			return "", err
		}
		return output, os.Rename(temporary, output)
	}
	// Look for the assembler and archiver that the driver uses.
	s = &standIn{directory: s.directory, root: s.root, driver: r.Driver, outlined: s.outlined}
	switch {
	case r.Crate != nil:
		err = s.compileCrate(r, directory, temporary)
	case r.Linker != "":
		err = s.linkActual(r, name, directory, temporary)
	default:
		err = s.compileActual(r, directory, temporary)
	}
	if err != nil {
		return "", err
	}
	return output, os.Rename(temporary, output)
}

// lockDirectory waits until no other process creates what goes in a directory. The build may run
// several programs that need it at the same time.
func lockDirectory(directory string) (*os.File, error) {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return nil, err
	}
	lock, err := os.Create(filepath.Join(directory, "lock"))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return nil, errors.Join(err, lock.Close())
	}
	return lock, nil
}

// outputName is the name by which programs that use a library look for it.
func outputName(r *units.Recipe) string {
	if l := parseInvocation(r.Args, r.Directory); l.shared && l.soname != "" {
		return filepath.Base(l.soname)
	}
	return "program"
}

func (s *standIn) compileActual(r *units.Recipe, directory, output string) error {
	source := r.Source
	assembly := filepath.Join(directory, "assembly.s")
	args := slices.Clone(r.Args)
	args[r.Output] = assembly
	for _, module := range r.Modules {
		// The compiler writes what it needs of these in the directory of the build.
		if _, err := s.create(module); err != nil {
			return err
		}
	}
	compiler, err := s.createProgram(r, r.Compiler)
	if err != nil {
		return err
	}
	if messages, err := runTool(r.Directory, r.Environment, append([]string{compiler}, args...)...); err != nil {
		if err := s.needGenerated(messages); err != nil {
			return err
		}
		return fmt.Errorf("compiling %s: %w\n%s", source, err, messages)
	}
	defer os.Remove(assembly)
	command := slices.Concat([]string{r.Driver}, r.Machine, []string{"-c", "-x", "assembler", "-o", output, assembly})
	if messages, err := runTool(r.Directory, r.Environment, command...); err != nil {
		return fmt.Errorf("assembling %s: %w\n%s", source, err, messages)
	}
	return nil
}

// linkActual links what a recipe is for. The output has a marker as well. So if the build
// installs it, that still tells which recipe this is.
func (s *standIn) linkActual(r *units.Recipe, name, directory, output string) error {
	args := slices.Clone(r.Args)
	args[r.Output] = output
	following := map[int][]string{}
	if !r.Partial {
		marker, err := s.markerObject(machine(r), name, directory)
		if err != nil {
			return err
		}
		following[len(args)-1] = append(following[len(args)-1], marker)
	}
	described := filepath.Join(directory, units.PartMap)
	if r.Map > 0 {
		args[r.Map] += described
	}
	// The map should have the original paths.
	var originals []string
	for _, i := range slices.Sorted(maps.Keys(r.Inputs)) {
		paths, err := s.inputFiles(r.Inputs[i])
		if err != nil {
			return err
		}
		if len(paths) == 0 {
			continue
		}
		if len(paths) > 1 {
			following[i] = append(following[i], paths[1:]...)
		}
		// Unlike for others, the name matters for a library that has no soname.
		args[i] = paths[0]
		originals = append(originals, paths[0], r.Inputs[i].Path)
	}
	linker, err := s.createProgram(r, r.Linker)
	if err != nil {
		return err
	}
	if messages, err := runTool(r.Directory, r.Environment, append([]string{linker}, units.InsertAfter(args, following)...)...); err != nil {
		// Linkers that lack this option use no other directory unless an argument has it.
		sysroot, _ := exec.Command(linker, "--print-sysroot").Output()
		_ = appendLines(s.state("failed_links"), append([]string{units.LinkPrefix + strings.TrimSpace(string(sysroot))}, args...)...)
		return fmt.Errorf("linking: %w\n%s", err, messages)
	}
	if r.Map > 0 {
		return replaceInFile(described, originals)
	}
	return nil
}

// machine returns the name of the one that a recipe links for.
func machine(r *units.Recipe) string {
	if slices.Contains(r.Args, binaries.Linker32) {
		return binaries.Linker32
	}
	return ""
}

func (s *standIn) markerObject(machine, name, directory string) (string, error) {
	assembler, err := s.actual("as")
	if err != nil {
		return "", err
	}
	option := "--64"
	if machine == binaries.Linker32 {
		option = "--32"
	}
	object := filepath.Join(directory, "marker.o")
	source := strings.TrimSuffix(object, ".o") + ".s"
	if err := os.WriteFile(source, []byte(placeholderCode(units.Marker+name)), 0o644); err != nil {
		return "", err
	}
	if messages, err := runTool(directory, nil, assembler, option, "-o", object, source); err != nil {
		return "", fmt.Errorf("%w: %s", err, messages)
	}
	return object, nil
}

// inputFiles creates the actual files for an input of the linker. An object that
// consists of others can be several.
func (s *standIn) inputFiles(i *units.Input) ([]string, error) {
	switch {
	case i.Contents != "":
		// Linker scripts can refer to files next to them, so use the original
		// for anything that still is the same. Members of archives only have a name.
		if filepath.IsAbs(i.Path) {
			if data, err := os.ReadFile(i.Path); err == nil && units.Digest(data) == i.Contents {
				return []string{i.Path}, nil
			}
		}
		return []string{s.state("contents", i.Contents)}, nil
	case i.Archive:
		archive, err := s.createArchive(i)
		return []string{archive}, err
	case len(i.Recipes) == 0:
		return []string{i.Path}, nil
	}
	var result []string
	for _, name := range i.Recipes {
		actual, err := s.create(name)
		if err != nil {
			return nil, err
		}
		result = append(result, actual)
	}
	return result, nil
}

// createArchive returns the path of an archive with the members of an input. Links share these,
// as configure scripts link many programs with the same libraries.
func (s *standIn) createArchive(i *units.Input) (string, error) {
	archiver, err := s.actual("ar")
	if err != nil {
		return "", err
	}
	key, err := json.Marshal([]any{archiver, i.Members})
	if err != nil {
		return "", err
	}
	kind := "archives"
	if s.outlined {
		kind = "outlined_archives"
	}
	directory := s.state(kind, units.Digest(key))
	lock, err := lockDirectory(directory)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	output := filepath.Join(directory, "archive.a")
	if _, err := os.Stat(output); err == nil {
		return output, nil
	}
	work, err := os.MkdirTemp(directory, "members-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	var members []string
	for number, m := range i.Members {
		files, err := s.inputFiles(m)
		if err != nil {
			return "", err
		}
		if len(files) == 1 {
			// Whatever lists the members should get their names.
			link := filepath.Join(work, fmt.Sprint(number), filepath.Base(m.Path))
			if err := errors.Join(os.Mkdir(filepath.Dir(link), 0o755), os.Symlink(files[0], link)); err != nil {
				return "", err
			}
			files[0] = link
		}
		members = append(members, files...)
	}
	// Archives can have several members of the same name.
	list, temporary := filepath.Join(work, "members"), filepath.Join(work, "archive.a")
	if err := os.WriteFile(list, []byte(strings.Join(members, "\n")+"\n"), 0o644); err != nil {
		return "", err
	}
	if messages, err := runTool(work, nil, archiver, "qcs", temporary, "@"+list); err != nil {
		return "", fmt.Errorf("creating an archive for %s: %w\n%s", i.Path, err, messages)
	}
	return output, os.Rename(temporary, output)
}
