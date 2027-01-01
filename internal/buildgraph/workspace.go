package buildgraph

import (
	"maps"
	"path"
	"slices"
	"strings"
)

// Workspace has graphs that depend on each other, by the repository that labels have.
type Workspace map[string]*Graph

// exporters finds what targets of each repository of a workspace make available.
type exporters struct {
	workspace Workspace
	// headers has all that any target of a repository has, and directories what it adds.
	headers     map[string]map[string]bool
	directories map[string][]string
	exported    map[string]map[string]bool
}

// location is a header in an include directory, which targets can have without each other.
type location struct{ header, directory string }

func (w Workspace) exporters() *exporters {
	e := &exporters{w, map[string]map[string]bool{}, map[string][]string{}, map[string]map[string]bool{}}
	for repository, graph := range w {
		headers, directories := map[string]bool{}, map[string]bool{}
		for name, rule := range graph.Rules {
			for _, header := range graph.Files(name, "hdrs", "textual_hdrs") {
				headers[header] = true
			}
			for _, directory := range rule.includeDirectories() {
				directories[directory] = true
			}
		}
		e.headers[repository], e.directories[repository] = headers, slices.Sorted(maps.Keys(directories))
	}
	return e
}

// exports returns the headers and include directories of a target for others, with the
// repository of each.
func (e *exporters) exports(repository, name string) map[string]bool {
	key := repository + "//" + name
	if exported, ok := e.exported[key]; ok {
		return exported
	}
	e.exported[key] = nil
	graph := e.workspace[repository]
	if graph == nil || graph.Rules[name] == nil {
		return nil
	}
	exported := map[string]bool{}
	for _, header := range graph.Files(name, "hdrs", "textual_hdrs") {
		exported[repository+"//"+header] = true
	}
	rule := graph.Rules[name]
	for _, directory := range rule.includeDirectories() {
		exported[directoryKey(repository, directory)] = true
	}
	for _, label := range slices.Concat(rule.Attributes["deps"], rule.Attributes["actual"]) {
		maps.Copy(exported, e.exports(locate(repository, rule.Package, label)))
	}
	e.exported[key] = exported
	return exported
}

func directoryKey(repository, directory string) string {
	return "directory " + repository + "//" + clean(directory)
}

// locate returns the repository and path of what a label in a package refers to.
func locate(repository, directory, label string) (string, string) {
	target := resolve(directory, label)
	if target[0] != '@' {
		return repository, target
	}
	other, name, _ := strings.Cut(target, "//")
	return other, name
}

// Missing returns the labels in a repository for which another one of the workspace has no
// target, by the target that has the label.
func (w Workspace) Missing(repository string) map[string][]string {
	missing := map[string][]string{}
	for name, rule := range w[repository].Rules {
		for _, attribute := range labels {
			for _, label := range rule.Attributes[attribute] {
				other, target := locate(repository, rule.Package, label)
				// Labels of files have no target, so leave these to Bazel.
				if graph := w[other]; other != repository && graph != nil && graph.Rules[target] == nil && path.Ext(target) == "" {
					missing[name] = append(missing[name], label)
				}
			}
		}
	}
	return missing
}

// Invisible returns headers of other repositories of the workspace that code includes without
// depending on them, by target. It only considers repositories that the project uses.
func (w Workspace) Invisible(repository string) map[string][]string {
	graph := w[repository]
	e := w.exporters()
	used := slices.DeleteFunc(graph.Repositories(), func(other string) bool { return w[other] == nil })
	found := map[string][]location{}
	result := map[string][]string{}
	for name, includes := range graph.Unresolved {
		rule := graph.Rules[name]
		visible := map[string]bool{}
		for _, label := range slices.Concat(rule.Attributes["deps"], rule.Attributes["implementation_deps"]) {
			maps.Copy(visible, e.exports(locate(repository, rule.Package, label)))
		}
		for _, include := range includes {
			if _, ok := found[include]; !ok {
				found[include] = e.find(used, include)
			}
			candidates := found[include]
			if len(candidates) > 0 && !slices.ContainsFunc(candidates, func(l location) bool { return visible[l.header] && visible[l.directory] }) {
				result[name] = append(result[name], include)
			}
		}
	}
	return result
}

// find returns the headers with a name in any include directory of some repositories.
func (e *exporters) find(repositories []string, include string) []location {
	var result []location
	for _, repository := range repositories {
		for _, directory := range e.directories[repository] {
			if header := path.Join(directory, include); e.headers[repository][header] {
				result = append(result, location{repository + "//" + header, directoryKey(repository, directory)})
			}
		}
	}
	return result
}
