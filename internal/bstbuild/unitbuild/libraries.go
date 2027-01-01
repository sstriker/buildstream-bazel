package unitbuild

import (
	"bytes"
	"debug/elf"
	"errors"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// scripted matches the libraries that a linker script refers to.
var scripted = regexp.MustCompile(`[^\s(),]+\.(?:so|a)(?:\.[\w.]+)?`)

// maximumScript is the size of files to look for these in.
const maximumScript = 64 << 10

// place is where an artifact has a file or link.
type place struct {
	artifact *artifact.Artifact
	name     string
}

// selection is of libraries, by their path in the sandbox.
type selection struct {
	// all has every library of the elements, and names has the paths for each name.
	all    map[string]place
	names  map[string][]string
	queue  []string
	result map[string]bool
}

func (s *selection) index(layout []bstbuild.Location, in *Inputs) error {
	for _, location := range layout {
		for _, element := range location.Elements {
			a := in.Artifacts[element]
			if a == nil || in.Staged[element] {
				continue
			}
			names, err := a.Files()
			if err != nil {
				return err
			}
			for _, name := range append(names, artifact.SortedKeys(a.Links)...) {
				if strings.HasPrefix(name, "usr/lib/debug/") {
					continue
				}
				full := path.Join(location.Directory, name)
				s.all[full] = place{a, name}
				if base := path.Base(name); !slices.Contains(s.names[base], full) {
					s.names[base] = append(s.names[base], full)
				}
			}
		}
	}
	return nil
}

func (s *selection) add(paths ...string) {
	for _, name := range paths {
		if _, exists := s.all[name]; exists && !s.result[name] {
			s.result[name] = true
			s.queue = append(s.queue, name)
		}
	}
}

// needed returns the names of libraries that a file refers to. This includes its own, as those
// that are linked to it refer to that. It may be another link than what the linker got.
func needed(full string) ([]string, error) {
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	if bytes.HasPrefix(data, []byte("\x7fELF")) {
		file, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		defer file.Close()
		if file.Type != elf.ET_DYN {
			return nil, nil
		}
		own, err := file.DynString(elf.DT_SONAME)
		if err != nil {
			return nil, err
		}
		others, err := file.ImportedLibraries()
		return append(own, others...), err
	}
	if units.IsArchive(data) || len(data) > maximumScript {
		return nil, nil
	}
	var result []string
	for _, name := range scripted.FindAll(data, -1) {
		result = append(result, path.Base(string(name)))
	}
	return result, nil
}

// follow adds all that the selected ones refer to.
func (s *selection) follow() error {
	for len(s.queue) > 0 {
		name := s.queue[0]
		s.queue = s.queue[1:]
		at := s.all[name]
		if target, isLink := at.artifact.Links[at.name]; isLink {
			if !path.IsAbs(target) {
				target = path.Join(path.Dir(name), target)
			}
			s.add(path.Clean(target))
			// It may go through a directory that is a link.
			s.add(s.names[path.Base(target)]...)
			continue
		}
		others, err := needed(at.artifact.Path + "/files/" + at.name)
		if err != nil {
			return err
		}
		for _, other := range others {
			s.add(s.names[other]...)
		}
	}
	return nil
}

// external calls a function for the inputs of links that other elements have.
func external(recipes map[string]*units.Recipe, visit func(name string)) {
	var visitInput func(i *units.Input)
	visitInput = func(i *units.Input) {
		if i.IsExternal() {
			visit(i.Path)
		}
		for _, m := range i.Members {
			visitInput(m)
		}
	}
	for _, r := range recipes {
		for _, i := range r.Inputs {
			visitInput(i)
		}
	}
}

// Libraries copies the libraries that linking needs from the artifacts of other elements,
// with those that these in turn need. So linking doesn't depend on the headers that artifacts
// have, or on anything else. The output has them in root/, and links.json for links.
func Libraries(layout []bstbuild.Location, in *Inputs, output string) error {
	if err := in.load(); err != nil {
		return err
	}
	recipes, err := units.LoadRecipes(in.Units)
	if err != nil {
		return err
	}
	s := &selection{all: map[string]place{}, names: map[string][]string{}, result: map[string]bool{}}
	if err := s.index(layout, in); err != nil {
		return err
	}
	external(recipes, func(name string) {
		s.add(path.Clean(name))
		// The path may go through a link, unlike the one of the file itself.
		s.add(s.names[path.Base(name)]...)
	})
	if err := s.follow(); err != nil {
		return err
	}
	links := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.result)) {
		at := s.all[name]
		if target, isLink := at.artifact.Links[at.name]; isLink {
			links[name] = target
			continue
		}
		if err := files.CopyContents(at.artifact.Path+"/files/"+at.name, output+"/root"+name); err != nil {
			return err
		}
	}
	return errors.Join(os.MkdirAll(output+"/root", 0o755), pyjson.WriteFile(output+"/links.json", links))
}
