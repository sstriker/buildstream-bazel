package main

import (
	"bytes"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
)

var words = regexp.MustCompile(`[\w.+-]+`)

// providers returns the elements that have a path, including any symlink it involves, and
// the actual path.
func (c *conversion) providers(name string) (map[string]bool, string) {
	const maximumSteps = 200
	result := map[string]bool{}
	remaining := strings.Split(strings.Trim(name, "/"), "/")
	resolved := ""
	for range maximumSteps {
		if len(remaining) == 0 {
			break
		}
		component := remaining[0]
		remaining = remaining[1:]
		if component == "" || component == "." {
			continue
		}
		if component == ".." {
			resolved = strings.TrimSuffix(path.Dir(resolved), "/")
			continue
		}
		next := resolved + "/" + component
		target, err := os.Readlink(c.Stage.Root + next)
		if err != nil {
			resolved = next
			continue
		}
		for element, a := range c.Artifacts {
			if _, ok := a.Links[next[1:]]; ok {
				result[element] = true
			}
		}
		if path.IsAbs(target) {
			resolved = ""
		}
		remaining = append(strings.Split(target, "/"), remaining...)
	}
	if o := c.originOf(c.Stage.Root + resolved); o != nil {
		result[o.element] = true
	}
	return result, resolved
}

// libraryPaths returns where an element has libraries.
func (c *conversion) libraryPaths(element string) ([]string, error) {
	a := c.Artifacts[element]
	paths, err := a.Files()
	if err != nil {
		return nil, err
	}
	var result []string
	for _, name := range append(paths, artifact.SortedKeys(a.Links)...) {
		if bstbuild.LibraryName(name) != "" {
			result = append(result, name)
		}
	}
	return result, nil
}

// elementsFor returns the elements that programs or plugins need to run, including those
// that have them.
func (c *conversion) elementsFor(paths []string) (map[string]bool, error) {
	libraries := map[string][]string{}
	for element := range c.Artifacts {
		names, err := c.libraryPaths(element)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			libraries[path.Base(name)] = append(libraries[path.Base(name)], "/"+name)
		}
	}
	seen, result := map[string]bool{}, map[string]bool{}
	queue := append([]string{"/bin/sh", "/lib64/ld-linux-x86-64.so.2"}, paths...)
	for len(queue) > 0 {
		name := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		if seen[name] {
			continue
		}
		seen[name] = true
		elements, resolved := c.providers(name)
		for element := range elements {
			result[element] = true
		}
		used, err := c.usedBy(resolved, libraries)
		if err != nil {
			return nil, err
		}
		queue = append(queue, used...)
	}
	return result, nil
}

// usedBy returns the paths of what a program or library of an element uses.
func (c *conversion) usedBy(name string, libraries map[string][]string) ([]string, error) {
	o := c.originOf(c.Stage.Root + name)
	if o == nil {
		return nil, nil
	}
	var result []string
	if actual, err := c.isActual(o.element, o.path); err != nil {
		return nil, err
	} else if !actual {
		// There is no telling which of the libraries it uses.
		for _, element := range c.Artifacts[o.element].Interface.Uses {
			if c.Artifacts[element] == nil {
				continue
			}
			names, err := c.libraryPaths(element)
			if err != nil {
				return nil, err
			}
			for _, name := range names {
				if !strings.HasSuffix(name, ".a") {
					result = append(result, "/"+name)
				}
			}
		}
		return result, nil
	}
	data, err := os.ReadFile(c.Stage.Root + name)
	if err != nil {
		return nil, err
	}
	needed, compiled := binaries.Needed(data)
	if !compiled {
		return c.programsIn(data)
	}
	for _, library := range needed {
		result = append(result, libraries[library]...)
	}
	return result, nil
}

// programsIn returns the paths of all programs that a script could run, going by the words
// in there.
func (c *conversion) programsIn(data []byte) ([]string, error) {
	if !bytes.HasPrefix(data, []byte("#!")) {
		return nil, nil
	}
	var result []string
	line, _, _ := bytes.Cut(data[2:], []byte("\n"))
	if fields := bytes.Fields(line); len(fields) > 0 {
		result = append(result, string(fields[0]))
	}
	for _, word := range words.FindAll(data, -1) {
		for _, directory := range bstbuild.ToolDirectories {
			name := directory + "/" + string(word)
			full, err := c.Stage.Locate(name)
			if err != nil {
				return nil, err
			}
			if artifact.IsFile(full) {
				result = append(result, name)
			}
		}
	}
	return result, nil
}
