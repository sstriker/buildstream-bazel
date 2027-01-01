package buildgraph

import (
	"maps"
	"path"
	"slices"
	"strings"

	"go.starlark.net/starlark"
)

// Graph is what the BUILD files of a repository declare. Targets and files are both by their
// path, as in package/name.
type Graph struct {
	Rules map[string]*Rule
	// Generated has the files that rules create, and the contents if these are known.
	Generated map[string]string
	// Missing has the labels of each target for which there is no target or file.
	Missing map[string][]string
	// Invisible has the headers in this repository that the code of each target includes
	// without depending on them. Unresolved has those that aren't in this repository.
	Invisible, Unresolved map[string][]string
}

// labels are the attributes that have them.
var labels = []string{
	"actual", "additional_linker_inputs", "data", "deps", "dynamic_deps", "hdrs", "implementation_deps",
	"interface_deps", "srcs", "textual_hdrs", "tools",
}

// Load evaluates the BUILD files below a directory, and reads the code that they refer to.
func Load(root string) (*Graph, error) {
	e := &evaluator{
		root: root, rules: map[string]*Rule{}, files: map[string]bool{}, packages: map[string][]string{},
		loaded: map[string]starlark.StringDict{},
	}
	if err := e.evaluate(); err != nil {
		return nil, err
	}
	g := &Graph{
		Rules: e.rules, Generated: map[string]string{},
		Missing: map[string][]string{}, Invisible: map[string][]string{}, Unresolved: map[string][]string{},
	}
	for _, rule := range g.Rules {
		for _, attribute := range []string{"out", "outs"} {
			for _, out := range rule.Attributes[attribute] {
				g.Generated[resolve(rule.Package, out)] = strings.Join(rule.Attributes["content"], "\n")
			}
		}
	}
	g.findMissing(e.files)
	newScanner(g, root, e.files).scan()
	for _, rule := range g.Rules {
		// It is large for some projects, and has no further use.
		delete(rule.Attributes, "content")
	}
	clear(g.Generated)
	return g, nil
}

func (g *Graph) findMissing(files map[string]bool) {
	for name, rule := range g.Rules {
		for _, attribute := range labels {
			for _, label := range rule.Attributes[attribute] {
				target := resolve(rule.Package, label)
				_, isGenerated := g.Generated[target]
				if g.Rules[target] == nil && !isGenerated && !files[target] && target[0] != '@' {
					g.Missing[name] = append(g.Missing[name], label)
				}
			}
		}
	}
}

// Repositories returns the other ones that targets depend on.
func (g *Graph) Repositories() []string {
	repositories := map[string]bool{}
	for _, rule := range g.Rules {
		for _, attribute := range labels {
			for _, label := range rule.Attributes[attribute] {
				if target := resolve(rule.Package, label); target[0] == '@' {
					repository, _, _ := strings.Cut(target, "//")
					repositories[repository] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(repositories))
}

// isCompiled returns whether a target has code of its own.
func (r *Rule) isCompiled() bool {
	switch r.Kind {
	case "cc_binary", "cc_library", "cc_test", "cuda_binary", "cuda_library", "cuda_test":
		return true
	}
	return false
}

// Files returns what attributes of a target refer to, including by way of other targets that
// only group files. It leaves out those of other repositories.
func (g *Graph) Files(name string, attributes ...string) []string {
	return g.addFiles(nil, name, attributes, map[string]bool{})
}

func (g *Graph) addFiles(files []string, name string, attributes []string, seen map[string]bool) []string {
	rule := g.Rules[name]
	seen[name] = true
	for _, attribute := range attributes {
		for _, label := range rule.Attributes[attribute] {
			target := resolve(rule.Package, label)
			other := g.Rules[target]
			switch {
			case target[0] == '@' || seen[target]:
			case other == nil || other.isCompiled():
				files = append(files, target)
			case other.Kind == "alias" || other.Kind == "filegroup":
				files = g.addFiles(files, target, []string{"actual", "srcs"}, seen)
			default:
				files = append(files, target)
				for _, out := range slices.Concat(other.Attributes["out"], other.Attributes["outs"]) {
					files = append(files, resolve(other.Package, out))
				}
			}
		}
	}
	return files
}

// Compiled returns the code that targets compile.
func (g *Graph) Compiled() map[string]bool {
	compiled := map[string]bool{}
	for name, rule := range g.Rules {
		if rule.isCompiled() {
			for _, file := range g.Files(name, "srcs") {
				if isCode(file) {
					compiled[file] = true
				}
			}
		}
	}
	return compiled
}

// isCode returns whether a file is one that gets compiled, instead of included.
func isCode(file string) bool {
	switch path.Ext(file) {
	case ".c", ".cc", ".cpp", ".cxx", ".C", ".cu":
		return true
	}
	return false
}

// SearchedBy returns the include directories that each library passes on to those that depend
// on it.
func (g *Graph) SearchedBy() map[string]map[string]bool {
	result := map[string]map[string]bool{}
	var visit func(name string) map[string]bool
	visit = func(name string) map[string]bool {
		if directories, ok := result[name]; ok {
			return directories
		}
		result[name] = nil
		rule := g.Rules[name]
		if rule == nil {
			return nil
		}
		directories := map[string]bool{}
		for _, directory := range rule.includeDirectories() {
			directories[directory] = true
		}
		for _, label := range slices.Concat(rule.Attributes["deps"], rule.Attributes["actual"]) {
			maps.Copy(directories, visit(resolve(rule.Package, label)))
		}
		result[name] = directories
		return directories
	}
	for name := range g.Rules {
		visit(name)
	}
	return result
}

// includeDirectories returns those that a target adds for others.
func (r *Rule) includeDirectories() []string {
	var directories []string
	for _, directory := range r.Attributes["includes"] {
		directories = append(directories, path.Join(r.Package, directory))
	}
	for _, prefix := range r.Attributes["strip_include_prefix"] {
		if absolute, ok := strings.CutPrefix(prefix, "/"); ok {
			directories = append(directories, path.Clean(absolute))
		} else {
			directories = append(directories, path.Join(r.Package, prefix))
		}
	}
	return directories
}
