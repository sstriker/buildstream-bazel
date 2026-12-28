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
	"mvdan.cc/sh/v3/expand"
	shell "mvdan.cc/sh/v3/syntax"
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

type command struct {
	// args is nil if it isn't a plain command, or needs to run to know them.
	args []string
	text string
	// stateful is whether it affects the commands after it.
	stateful bool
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

// Split returns the parts of a shell script. This is the script as a whole if
// nothing is recognized, or if its commands depend on each other's variables.
func (r Recognizers) Split(script string, env []string) ([]Part, error) {
	whole := []Part{{Script: script}}
	commands, err := parse(script, env)
	if err != nil || commands == nil {
		// The shell of the image can support more than the parser does.
		return whole, nil
	}
	var parts []Part
	separable := true
	for len(commands) > 0 {
		part, consumed, err := r.recognize(commands)
		if err != nil {
			return nil, err
		}
		if consumed == 0 {
			part, consumed = Part{}, 1
		}
		var texts []string
		for _, c := range commands[:consumed] {
			texts = append(texts, c.text)
			if c.stateful && consumed < len(commands) {
				separable = false
			}
		}
		part.Script = strings.Join(texts, " && ")
		if last := len(parts) - 1; part.Kind == "" && last >= 0 && parts[last].Kind == "" {
			parts[last].Script += " && " + part.Script
		} else {
			parts = append(parts, part)
		}
		commands = commands[consumed:]
	}
	if len(parts) == 1 && parts[0].Kind == "" || len(parts) > 1 && !separable {
		return whole, nil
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

// stateful has commands that affect the ones after them, so can't be separated from these.
var stateful = map[string]bool{
	".": true, "alias": true, "cd": true, "eval": true, "exec": true, "exit": true, "export": true, "popd": true,
	"pushd": true, "read": true, "set": true, "shopt": true, "source": true, "trap": true, "ulimit": true,
	"umask": true, "unset": true,
}

// parse returns the commands of a script that consists of commands that only
// run if the previous one succeeded, or nil for any other script.
func parse(script string, env []string) ([]command, error) {
	file, err := shell.NewParser(shell.Variant(shell.LangPOSIX)).Parse(strings.NewReader(script), "")
	if err != nil {
		return nil, err
	}
	if len(file.Stmts) != 1 {
		return nil, nil
	}
	var statements []*shell.Stmt
	var flatten func(*shell.Stmt)
	flatten = func(s *shell.Stmt) {
		if b, ok := s.Cmd.(*shell.BinaryCmd); ok && b.Op == shell.AndStmt && !s.Negated && !s.Background && len(s.Redirs) == 0 {
			flatten(b.X)
			flatten(b.Y)
			return
		}
		statements = append(statements, s)
	}
	flatten(file.Stmts[0])
	config := &expand.Config{Env: expand.ListEnviron(env...), NoUnset: true}
	printer := shell.NewPrinter(shell.SingleLine(true))
	var result []command
	for _, s := range statements {
		var text strings.Builder
		if err := printer.Print(&text, s); err != nil {
			return nil, err
		}
		c := command{text: text.String()}
		if call, ok := s.Cmd.(*shell.CallExpr); ok && !s.Negated && !s.Background {
			if len(call.Args) == 0 {
				// Variables that later commands may use.
				return nil, nil
			}
			c.stateful = stateful[call.Args[0].Lit()]
			if len(s.Redirs) == 0 && len(call.Assigns) == 0 && !hasCommands(call) {
				if args, err := expand.Fields(config, call.Args...); err == nil {
					c.args = args
				}
			}
		} else if s.Background {
			return nil, nil
		}
		result = append(result, c)
	}
	return result, nil
}

// hasCommands returns whether arguments have the output of other commands. The
// number of processors doesn't affect results, so gets replaced.
func hasCommands(call *shell.CallExpr) bool {
	found := false
	shell.Walk(call, func(n shell.Node) bool {
		switch n := n.(type) {
		case *shell.Word:
			for i, p := range n.Parts {
				if s, ok := p.(*shell.CmdSubst); ok && isProcessors(s) {
					n.Parts[i] = &shell.Lit{Value: "1"}
				}
			}
		case *shell.CmdSubst, *shell.ProcSubst:
			found = true
		}
		return true
	})
	return found
}

func isProcessors(s *shell.CmdSubst) bool {
	if len(s.Stmts) != 1 {
		return false
	}
	call, ok := s.Stmts[0].Cmd.(*shell.CallExpr)
	return ok && len(call.Args) > 0 && call.Args[0].Lit() == "nproc"
}
