package main

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/buildgraph"
)

// results are the conversions of a version, by project.
type results map[string]*conversion

func (r results) workspace(projects []*project) buildgraph.Workspace {
	workspace := buildgraph.Workspace{}
	for _, p := range projects {
		if c := r[p.Name]; c.Failure == "" {
			workspace[p.repository()] = c.Graph
		}
	}
	return workspace
}

// finding is a kind of difference between both conversions of a project.
type finding struct {
	title string
	items []string
	// isRegression is for what can't be intended.
	isRegression bool
}

// flatten returns "<target>: <value>" for each value.
func flatten(values ...map[string][]string) map[string]bool {
	result := map[string]bool{}
	for _, byTarget := range values {
		for target, list := range byTarget {
			for _, value := range list {
				result[target+": "+value] = true
			}
		}
	}
	return result
}

// added returns what is only in the second of two sets.
func added(base, changed map[string]bool) []string {
	var result []string
	for item := range changed {
		if !base[item] {
			result = append(result, item)
		}
	}
	slices.Sort(result)
	return result
}

// searched returns the include directories that libraries have in both versions.
func searched(g, other *buildgraph.Graph) map[string]bool {
	result := map[string]bool{}
	for target, directories := range g.SearchedBy() {
		if other.Rules[target] != nil {
			for directory := range directories {
				result[target+": "+directory] = true
			}
		}
	}
	return result
}

func targets(g *buildgraph.Graph) map[string]bool {
	result := map[string]bool{}
	for name := range maps.Keys(g.Rules) {
		result[name] = true
	}
	return result
}

// compare returns how the conversion of a project changed.
func compare(p *project, base, changed *conversion, baseWorkspace, changedWorkspace buildgraph.Workspace) []finding {
	switch {
	case changed.Failure != "" && base.Failure != "":
		return nil
	case changed.Failure != "":
		return []finding{{"doesn't convert any more", strings.Split(strings.TrimSpace(changed.Failure), "\n"), true}}
	case base.Failure != "":
		return []finding{{"converts now", nil, false}}
	}
	repository := p.repository()
	findings := []finding{
		{"includes of code that can't be found any more", added(
			flatten(base.Graph.Invisible, baseWorkspace.Invisible(repository)),
			flatten(changed.Graph.Invisible, changedWorkspace.Invisible(repository))), true},
		{"labels without a target or file", added(
			flatten(base.Graph.Missing, baseWorkspace.Missing(repository)),
			flatten(changed.Graph.Missing, changedWorkspace.Missing(repository))), true},
		{"code that doesn't get compiled any more", added(changed.Graph.Compiled(), base.Graph.Compiled()), false},
		{"targets that are gone", added(targets(changed.Graph), targets(base.Graph)), false},
		{"include directories that targets don't pass on any more", added(searched(changed.Graph, base.Graph), searched(base.Graph, changed.Graph)), false},
		{"new entries in the list of what is left to do", added(base.Todos, changed.Todos), false},
	}
	return slices.DeleteFunc(findings, func(f finding) bool { return len(f.items) == 0 })
}

// report writes the differences, and returns whether there are regressions.
func report(w io.Writer, projects []*project, base, changed results, maximum int) bool {
	baseWorkspace, changedWorkspace := base.workspace(projects), changed.workspace(projects)
	regressions, same := 0, 0
	for _, p := range projects {
		b, c := base[p.Name], changed[p.Name]
		findings := compare(p, b, c, baseWorkspace, changedWorkspace)
		isSame := b.Failure == "" && c.Failure == "" && b.Digest == c.Digest
		if isSame {
			same++
		}
		if len(findings) == 0 {
			if status := status(b, c); status != "" {
				fmt.Fprintf(w, "%s: %s\n", p.Name, status)
			}
			continue
		}
		fmt.Fprintf(w, "%s:\n", p.Name)
		for _, f := range findings {
			regressions += writeFinding(w, f, maximum)
		}
	}
	fmt.Fprintf(w, "%d projects, %d of which have the same BUILD files; %d regressions\n", len(projects), same, regressions)
	return regressions > 0
}

// status describes a project that has no findings, unless nothing changed.
func status(base, changed *conversion) string {
	switch {
	case changed.Failure != "":
		return "doesn't convert, like before"
	case base.Digest != changed.Digest:
		return "changed"
	}
	return ""
}

// writeFinding returns the number of regressions.
func writeFinding(w io.Writer, f finding, maximum int) int {
	kind := "check"
	if f.isRegression {
		kind = "REGRESSION"
	}
	if f.items == nil {
		fmt.Fprintf(w, "  %s\n", f.title)
		return 0
	}
	fmt.Fprintf(w, "  %s: %d %s\n", kind, len(f.items), f.title)
	for _, item := range f.items[:min(len(f.items), maximum)] {
		fmt.Fprintf(w, "    %s\n", item)
	}
	if more := len(f.items) - maximum; more > 0 {
		fmt.Fprintf(w, "    and %d more\n", more)
	}
	if f.isRegression {
		return 1
	}
	return 0
}
