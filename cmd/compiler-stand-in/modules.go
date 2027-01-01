package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// modulePath is where the state has which recipe creates a module. By default, the compiler
// looks for modules in the directory that it runs in.
func (s *standIn) modulePath(cwd, name string) string {
	return s.state("modules", units.Digest([]byte(cwd+"\x00"+name)))
}

// importedModules returns the recipes of the modules that code imports, each after those that it
// needs itself. If there is none for a module, compiling the code reports that.
func (s *standIn) importedModules(cwd string, names []string) ([]string, error) {
	var result []string
	add := func(recipe string) {
		if !slices.Contains(result, recipe) {
			result = append(result, recipe)
		}
	}
	for _, name := range names {
		data, err := os.ReadFile(s.modulePath(cwd, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		recipe := string(data)
		r, err := s.load(recipe)
		if err != nil {
			return nil, err
		}
		for _, other := range r.Modules {
			add(other)
		}
		add(recipe)
	}
	return result, nil
}

// addModule stores which recipe creates a module.
func (s *standIn) addModule(cwd, name, recipe string) error {
	path := s.modulePath(cwd, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeAtomically(path, []byte(recipe), 0o644)
}
