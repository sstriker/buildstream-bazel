// Package recognize finds commands that have a better equivalent than running
// them. Recognizers are written in Starlark. See builtin/ for examples.
package recognize

import (
	"embed"
	"fmt"
	"io/fs"
	"sort"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

//go:embed builtin/*.star
var builtin embed.FS

// Part is one or more consecutive commands of a RUN instruction.
type Part struct {
	// Kind is that of the recognizer's result, or empty for other commands.
	Kind string
	// Attributes are what else the recognizer returned.
	Attributes map[string]any
	// Script consists of the commands themselves.
	Script string
}

type recognizer struct {
	name     string
	function starlark.Callable
}

// Recognizers are in the order in which they get tried.
type Recognizers []recognizer

// Load returns the built-in recognizers. Files of the same name in overrides
// replace these, and others get added.
func Load(overrides fs.FS) (Recognizers, error) {
	sources := map[string][]byte{}
	embedded, _ := fs.Sub(builtin, "builtin")
	for _, source := range []fs.FS{embedded, overrides} {
		if source == nil {
			continue
		}
		names, err := fs.Glob(source, "*.star")
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			if sources[name], err = fs.ReadFile(source, name); err != nil {
				return nil, err
			}
		}
	}
	var result Recognizers
	for name, source := range sources {
		globals, err := starlark.ExecFileOptions(&syntax.FileOptions{}, &starlark.Thread{Name: name}, name, source, nil)
		if err != nil {
			return nil, err
		}
		function, ok := globals["recognize"].(starlark.Callable)
		if !ok {
			return nil, fmt.Errorf("%s has no function recognize()", name)
		}
		result = append(result, recognizer{name: name, function: function})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].name < result[j].name })
	return result, nil
}

// Split returns the parts of a shell script that runs in a directory. This is
// the script as a whole if nothing is recognized, or if its commands depend on
// each other in ways that aren't known.
func (r Recognizers) Split(script, directory string, env []string) ([]Part, error) {
	whole := []Part{{Script: script}}
	commands := parse(script, directory, env)
	if commands == nil {
		// The shell of the image can support more than the parser does.
		return whole, nil
	}
	start := state{directory: directory}
	type group struct {
		Part
		commands []command
	}
	var groups []group
	for len(commands) > 0 {
		part, consumed, err := r.recognize(commands)
		if err != nil {
			return nil, err
		}
		if consumed == 0 {
			part, consumed = Part{}, 1
		}
		if last := len(groups) - 1; part.Kind == "" && last >= 0 && groups[last].Kind == "" {
			groups[last].commands = append(groups[last].commands, commands[:consumed]...)
		} else {
			groups = append(groups, group{part, commands[:consumed:consumed]})
		}
		commands = commands[consumed:]
	}
	if len(groups) == 1 && groups[0].Kind == "" {
		return whole, nil
	}
	var parts []Part
	for i, g := range groups {
		var texts []string
		current := start
		for j, c := range g.commands {
			if c.stateful && (i < len(groups)-1 || j < len(g.commands)-1) {
				return whole, nil
			}
			changes, ok := current.to(c.state)
			if !ok {
				return whole, nil
			}
			texts = append(append(texts, changes...), c.text)
			current = c.state
		}
		g.Script = strings.Join(texts, " && ")
		parts = append(parts, g.Part)
	}
	return parts, nil
}

func (r Recognizers) recognize(commands []command) (Part, int, error) {
	list := make([]starlark.Value, 0, len(commands))
	for _, c := range commands {
		if c.args == nil {
			// Nothing beyond this point can be part of it.
			break
		}
		args := make([]starlark.Value, 0, len(c.args))
		for _, a := range c.args {
			args = append(args, starlark.String(a))
		}
		list = append(list, starlark.NewList(args))
	}
	if len(list) == 0 {
		return Part{}, 0, nil
	}
	for _, recognizer := range r {
		argument := starlark.NewList(append([]starlark.Value{}, list...))
		argument.Freeze()
		value, err := starlark.Call(&starlark.Thread{Name: recognizer.name}, recognizer.function, starlark.Tuple{argument}, nil)
		if err != nil {
			return Part{}, 0, fmt.Errorf("%s: %w", recognizer.name, err)
		}
		if value == starlark.None {
			continue
		}
		part, consumed, err := unpack(value, len(list))
		if err != nil {
			return Part{}, 0, fmt.Errorf("%s: %w", recognizer.name, err)
		}
		return part, consumed, nil
	}
	return Part{}, 0, nil
}

func unpack(value starlark.Value, maximum int) (Part, int, error) {
	dict, ok := value.(*starlark.Dict)
	if !ok {
		return Part{}, 0, fmt.Errorf("recognize() returned a %s instead of a dict or None", value.Type())
	}
	part, consumed := Part{Attributes: map[string]any{}}, 0
	for _, item := range dict.Items() {
		key, _ := starlark.AsString(item[0])
		switch v := item[1].(type) {
		case starlark.String:
			part.Attributes[key] = string(v)
		case starlark.Bool:
			part.Attributes[key] = bool(v)
		case starlark.Int:
			n, _ := v.Int64()
			part.Attributes[key] = int(n)
		case *starlark.List:
			strings := []string{}
			for i := range v.Len() {
				s, ok := starlark.AsString(v.Index(i))
				if !ok {
					return Part{}, 0, fmt.Errorf("%s is not a list of strings", key)
				}
				strings = append(strings, s)
			}
			part.Attributes[key] = strings
		default:
			return Part{}, 0, fmt.Errorf("%s has type %s", key, v.Type())
		}
	}
	part.Kind, _ = part.Attributes["kind"].(string)
	consumed, _ = part.Attributes["commands"].(int)
	delete(part.Attributes, "kind")
	delete(part.Attributes, "commands")
	if part.Kind == "" || consumed < 1 || consumed > maximum {
		return Part{}, 0, fmt.Errorf("recognize() needs to return a kind, and how many of the %d commands it covers", maximum)
	}
	return part, consumed, nil
}
