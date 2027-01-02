package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// maximumCompilations is how many files this compiles for a program that the build runs, if
// it can ask for that instead. Those of GCC that generate code consist of about 70, most of
// them small ones of libiberty. If something else had to compile these first, the build would
// not get to the compiler that it runs later on.
const maximumCompilations = 100

// linkerPrograms are what collect2 runs, and what the scripts that GCC has for these in its
// own build are called.
var linkerPrograms = []string{"as", "collect-ld", "ld", "nm", "real-ld", "strip"}

// isSubprogram is whether a compiler driver runs a program to compile or link.
func isSubprogram(name string) bool {
	return slices.Contains([]string{"cc1", "cc1plus", "cc1obj", "cc1objplus", "collect2"}, name)
}

func (s *standIn) provided(name string) string {
	return filepath.Join(s.directory, "programs", name)
}

// given returns the path of what something else created for a recipe, if it did and that
// suffices. That's always the case for the outline of a map.
func (s *standIn) given(name string, r *units.Recipe) string {
	if s.isProvided(name) {
		return s.provided(name)
	}
	outline := filepath.Join(s.directory, "outlines", name)
	if s.outlined || r.Part == units.PartMap {
		if _, err := os.Stat(outline); err == nil {
			return outline
		}
	}
	return ""
}

// isProvided is whether something else created the output of a recipe.
func (s *standIn) isProvided(name string) bool {
	_, err := os.Stat(s.provided(name))
	return err == nil
}

// isCreated is whether this program already did.
func (s *standIn) isCreated(name string) bool {
	_, err := os.Stat(s.state("actual", name, "object.o"))
	return err == nil
}

// asks is whether something else compiles what this asks for, so that it doesn't have to.
func (s *standIn) asks() bool {
	_, err := os.Stat(filepath.Join(s.directory, "ask"))
	return err == nil
}

// askFor fails if a program takes more to compile than the given number of files, and
// something else can do that. Zero is for programs that have to come from there.
func (s *standIn) askFor(name string, maximum int) error {
	if !s.asks() {
		return nil
	}
	r, err := s.load(name)
	if err != nil {
		return err
	}
	if s.given(name, r) != "" {
		return nil
	}
	recipes, err := s.compilations(name)
	if err != nil {
		return err
	}
	if maximum > 0 {
		// Such as for a check that links with the same library.
		maps.DeleteFunc(recipes, func(name string, _ *units.Recipe) bool { return s.isCreated(name) })
	}
	if len(recipes) <= maximum {
		return nil
	}
	list := "needed_programs"
	if r.Part == units.PartMap {
		described, err := s.load(r.Inputs[0].Recipes[0])
		if err != nil {
			return err
		}
		if described.Partial {
			list = "inspected"
		}
	}
	if err := errors.Join(appendLines(s.state(list), name), s.stopCommand()); err != nil {
		return err
	}
	return fmt.Errorf("needs a program that %d files get compiled for", len(recipes))
}

// recipeOf returns the digest of the recipe that a placeholder or its replacement has.
func recipeOf(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	match := units.Markers.FindSubmatch(data)
	if match == nil {
		return "", fmt.Errorf("%s is not a placeholder", path)
	}
	return string(match[1]), nil
}

// createOwn returns the path of the actual program that this has the place of, if the
// project builds that.
func (s *standIn) createOwn() (string, error) {
	name, err := recipeOf(s.own)
	if err != nil {
		return "", err
	}
	// Units have to refer to it, so it never is something to compile in passing.
	if err := s.askFor(name, 0); err != nil {
		return "", err
	}
	// That runs other programs, for which this is not in the place of anything.
	plain := newStandIn(s.directory)
	if err := plain.compileFor(name); err != nil {
		return "", err
	}
	return plain.create(name)
}

// programPath returns the path that recipes have for the program that this is in place of.
func (s *standIn) programPath() (string, error) {
	path, err := s.actual(s.program)
	if s.own != "" {
		path = s.own
	}
	return path, err
}

// createProgram returns the path of a program that a recipe runs.
func (s *standIn) createProgram(r *units.Recipe, path string) (string, error) {
	if own := r.Programs[path]; own != nil && len(own.Recipes) == 1 {
		return s.create(own.Recipes[0])
	}
	return path, nil
}

// addOwnPrograms adds those of a recipe that the project builds, given the options of the
// compiler driver. The programs that these run in turn can be scripts of the project.
func (s *standIn) addOwnPrograms(r *units.Recipe, options []string) error {
	if s.own == "" && !s.isBuilt(r.Driver) {
		return nil
	}
	r.Programs = map[string]*units.Input{}
	add := func(path string) error {
		if _, err := os.Stat(path); err != nil || !s.isBuilt(path) {
			return nil
		}
		input, err := s.describe(path)
		r.Programs[path] = input
		return err
	}
	paths := []string{r.Driver, s.own}
	if r.Linker == "" {
		for i, a := range options {
			directory, ok := strings.CutPrefix(a, "-B")
			// The driver splits it.
			if directory == "" && i+1 < len(options) {
				directory = options[i+1]
			}
			if ok && directory != "" {
				r.Machine = append(r.Machine, "-B"+directory)
				paths = append(paths, filepath.Join(absolute(r.Directory, directory), "as"))
			}
		}
	} else {
		var directories []string
		for _, directory := range filepath.SplitList(os.Getenv("COMPILER_PATH")) {
			if filepath.Clean(directory) == filepath.Join(s.directory, "ld") {
				continue
			}
			directories = append(directories, directory)
			for _, name := range linkerPrograms {
				paths = append(paths, filepath.Join(absolute(r.Directory, directory), name))
			}
		}
		r.Environment = append(r.Environment, "COMPILER_PATH="+strings.Join(directories, string(filepath.ListSeparator)))
	}
	for _, path := range paths {
		if path == "" {
			continue
		}
		if err := add(path); err != nil {
			return err
		}
	}
	return nil
}

// linkProgram has a program be available by another name as well. Nothing changes these, and
// those of a compiler are large, so this only copies one if it has to.
func linkProgram(from, to string) error {
	if err := removeFile(to); err != nil {
		return err
	}
	if info, err := os.Lstat(from); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o555 == 0o555 && os.Link(from, to) == nil {
		return nil
	}
	return copyProgram(from, to)
}

// copyProgram copies a file that can be a link to one in another file system.
func copyProgram(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	target, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(target, source)
	if closeErr := target.Close(); err == nil {
		err = closeErr
	}
	return err
}
