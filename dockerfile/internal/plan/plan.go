// Package plan decides how each step of a Dockerfile gets its layer.
//
// Most become targets. The steps before a project that gets converted need to
// be repositories, as Bazel can't load the project's targets without them.
package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/dockerfile/internal/graph"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/lock"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/recognize"
)

// Kind is the way in which a layer gets created.
type Kind int

// Kinds of layers.
const (
	Base Kind = iota
	Copy
	Run
	Packages
	CMake
)

// Layer is one or, if it is a Base, more layers of a file system.
type Layer struct {
	Name     string
	Comments []string
	Kind     Kind
	// Parents are what it gets added to, in order.
	Parents []*Layer
	// Repository is whether it gets created before targets are known.
	Repository bool

	Image   string
	Actions []graph.Action
	// Runs has more than one entry if several instructions are converted as one.
	Runs       []*graph.Run
	Requested  []string
	Recommends bool
	Upgrade    bool

	// Environment are the parents of a project that don't depend on the build
	// context, and Copies the others.
	Environment []*Layer
	Copies      []*Layer
}

// Plan is for a Dockerfile.
type Plan struct {
	Layers []*Layer
	Result []*Layer
	// steps has the layers of each step, which excludes those of its parents.
	steps map[*graph.Step][]*Layer
}

// All returns a layer and those before it.
func (l *Layer) All() []*Layer { return append(slices.Clone(l.Parents), l) }

// Request returns the packages to install.
func (l *Layer) Request() lock.Request {
	return lock.Request{Names: l.Requested, Recommends: l.Recommends, Upgrade: l.Upgrade}
}

// usesContext returns whether a layer depends on the build context.
func (l *Layer) usesContext() bool {
	return slices.ContainsFunc(l.Actions, func(a graph.Action) bool { return a.Kind == "copy" && a.Step == nil })
}

// New returns the plan for a Dockerfile.
func New(g *graph.Graph, recognizers recognize.Recognizers) (*Plan, error) {
	p := &Plan{steps: map[*graph.Step][]*Layer{}}
	dependents := map[*graph.Step]int{}
	for _, s := range g.Steps {
		// Those further away also are parents of these.
		if n := len(s.Parents); n > 0 {
			dependents[s.Parents[n-1]]++
		}
		for _, a := range actions(s) {
			if a.Step != nil {
				dependents[a.Step]++
			}
		}
	}
	for _, s := range g.Steps {
		if err := p.add(s, recognizers, dependents); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Command, err)
		}
	}
	p.Result = p.of(g.Result)
	for _, l := range p.Layers {
		if l.Kind == CMake {
			for _, e := range l.Environment {
				if err := e.toRepository(p); err != nil {
					return nil, err
				}
			}
		}
	}
	return p, nil
}

func actions(s *graph.Step) []graph.Action {
	if s.Copy == nil {
		return nil
	}
	return s.Copy.Actions
}

// of returns the layers of steps.
func (p *Plan) of(steps []*graph.Step) []*Layer {
	var result []*Layer
	for _, s := range steps {
		result = append(result, p.steps[s]...)
	}
	return result
}

// Of returns the last layer of a step, given that the others precede it.
func (p *Plan) Of(s *graph.Step) *Layer {
	for {
		if layers := p.steps[s]; len(layers) > 0 {
			return layers[len(layers)-1]
		}
		s = s.Parents[len(s.Parents)-1]
	}
}

// LayersOf returns how many layers a step has. This is zero if it is converted
// together with an earlier one.
func (p *Plan) LayersOf(s *graph.Step) int { return len(p.steps[s]) }

func (p *Plan) add(s *graph.Step, recognizers recognize.Recognizers, dependents map[*graph.Step]int) error {
	layer := &Layer{Name: s.Name, Comments: []string{s.Command}, Parents: p.of(s.Parents)}
	switch {
	case s.Image != nil:
		layer.Kind, layer.Image = Base, s.Image.Ref
	case s.Copy != nil:
		layer.Kind, layer.Actions = Copy, s.Copy.Actions
	default:
		return p.addRun(s, layer, recognizers, dependents)
	}
	p.append(s, layer)
	return nil
}

func (p *Plan) append(s *graph.Step, l *Layer) {
	p.Layers = append(p.Layers, l)
	p.steps[s] = append(p.steps[s], l)
}

func (p *Plan) addRun(s *graph.Step, first *Layer, recognizers recognize.Recognizers, dependents map[*graph.Step]int) error {
	parts := []recognize.Part{{}}
	if a := s.Run.Args; len(a) == 3 && strings.HasSuffix(a[0], "sh") && a[1] == "-c" && s.Run.User == "" {
		var err error
		if parts, err = recognizers.Split(a[2], s.Run.Dir, s.Run.Env); err != nil {
			return err
		}
	}
	for i, part := range parts {
		run := s.Run
		if part.Script != "" {
			c := *run
			c.Args = []string{run.Args[0], run.Args[1], part.Script}
			run = &c
		}
		layer := first
		if i > 0 {
			layer = &Layer{Name: fmt.Sprintf("%s_part_%d", s.Name, i+1), Comments: first.Comments}
		}
		// What precedes it includes the parts before it.
		layer.Parents = append(p.of(s.Parents), p.steps[s]...)
		layer.Kind, layer.Runs = Run, []*graph.Run{run}
		switch part.Kind {
		case "":
		case "apt":
			layer.Kind = Packages
			layer.Requested, _ = part.Attributes["packages"].([]string)
			layer.Recommends, _ = part.Attributes["recommends"].(bool)
			layer.Upgrade, _ = part.Attributes["upgrade"].(bool)
		case "cmake":
			configures, _ := part.Attributes["configures"].(bool)
			if previous := last(layer.Parents); !configures && previous != nil && previous.Kind == CMake {
				// Only this step continues with it, so nothing notices that
				// the previous instruction does more than it should.
				if parent := last(s.Parents); i > 0 || dependents[parent] == 1 {
					previous.Runs = append(previous.Runs, run)
					if i == 0 {
						previous.Comments = append(previous.Comments, s.Command)
					}
					continue
				}
			}
			if configures {
				layer.toProject()
			}
		default:
			return fmt.Errorf("a recognizer returned the unknown kind %s", part.Kind)
		}
		p.append(s, layer)
	}
	return nil
}

func last[T any](list []T) (zero T) {
	if len(list) == 0 {
		return zero
	}
	return list[len(list)-1]
}

// toProject has the layer converted if that is possible: the files of the build
// context need to be the last ones that get added before it. Other commands that
// use these would have to run again for each edit before anything can be built.
func (l *Layer) toProject() {
	first := slices.IndexFunc(l.Parents, (*Layer).usesContext)
	if first < 0 {
		return
	}
	for _, p := range l.Parents[first:] {
		if p.Kind != Copy || slices.ContainsFunc(p.Actions, func(a graph.Action) bool { return a.Step != nil }) {
			return
		}
	}
	l.Kind = CMake
	l.Environment, l.Copies = l.Parents[:first], l.Parents[first:]
}

func (l *Layer) toRepository(p *Plan) error {
	if l.Repository {
		return nil
	}
	l.Repository = true
	if l.Kind == CMake {
		return fmt.Errorf("%s: a project that gets built with the results of another one is not supported yet", l.Comments[0])
	}
	for _, d := range l.dependencies(p) {
		if d.usesContext() {
			return fmt.Errorf("%s: another project is needed for its environment, which is not supported yet", l.Comments[0])
		}
		if err := d.toRepository(p); err != nil {
			return err
		}
	}
	return nil
}

func (l *Layer) dependencies(p *Plan) []*Layer {
	result := slices.Clone(l.Parents)
	for _, a := range l.Actions {
		if a.Step != nil {
			result = append(result, p.Of(a.Step).All()...)
		}
	}
	return result
}
