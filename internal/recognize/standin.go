package recognize

import (
	"fmt"
	"io/fs"
	"path"
	"strings"
	"sync"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Invocation is a program that is about to run, for StandIn.
type Invocation struct {
	// Driver is the name of the program, without its directory.
	Driver string
	Args   []string
	// Contents returns what a file has, given its path as it is in Args. Files
	// may lack all but the lines that matter for this: see internal/bstbuild/narrow.
	Contents func(path string) (string, error)
}

// Writes is what a program would write.
type Writes struct {
	// Files are paths, relative to the working directory of the program.
	Files []string
	// Stdout is whether it writes its result there.
	Stdout bool
	// Inputs are files of which the program copies code, or at least the
	// #include directives, to its output.
	Inputs []string
	// Includes has the names of other files that the output includes.
	Includes []string
}

var (
	toolsOnce sync.Once
	tools     map[string]string
)

// StandInTools maps the names of the programs that StandIn knows to the file
// of the recognizer that does. That has to be its first line, as in
//
//	# Stands in for: bison, yacc
//
// This is so that not all of them have to be compiled each time.
func StandInTools() map[string]string {
	toolsOnce.Do(func() {
		tools = map[string]string{}
		names, err := fs.Glob(builtinRecognizerFS, "builtin/*.star")
		if err != nil {
			panic(err)
		}
		for _, name := range names {
			src, err := builtinRecognizerFS.ReadFile(name)
			if err != nil {
				panic(err)
			}
			first, _, _ := strings.Cut(string(src), "\n")
			if list, ok := strings.CutPrefix(first, "# Stands in for: "); ok {
				for _, tool := range strings.Split(list, ", ") {
					tools[tool] = name
				}
			}
		}
	})
	return tools
}

// StandIn returns what a program would write, or nil if there is no telling
// without running it. It never guesses: what recognizers don't know about a
// program has them decline.
func StandIn(i Invocation) (*Writes, error) {
	name, ok := StandInTools()[i.Driver]
	if !ok {
		return nil, nil
	}
	src, err := builtinRecognizerFS.ReadFile(name)
	if err != nil {
		return nil, err
	}
	r, err := compileStarlarkRecognizer(path.Base(name), src)
	if err != nil {
		return nil, err
	}
	return r.standsIn(i)
}

func (r *starlarkRecognizer) standsIn(i Invocation) (*Writes, error) {
	if r.standIn == nil {
		return nil, fmt.Errorf("recognizer %q has no function stand_in", r.name)
	}
	contents := starlark.NewBuiltin("contents", func(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var name string
		if err := starlark.UnpackArgs(b.Name(), args, kwargs, "path", &name); err != nil {
			return nil, err
		}
		body, err := i.Contents(name)
		if err != nil {
			// The program is going to tell about it.
			return starlark.None, nil
		}
		return starlark.String(body), nil
	})
	thread := &starlark.Thread{Name: "recognizer-stand-in:" + r.name}
	v, err := starlark.Call(thread, r.standIn, starlark.Tuple{starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"driver":   starlark.String(i.Driver),
		"args":     stringsToStarlark(i.Args),
		"contents": contents,
	})}, nil)
	if err != nil {
		return nil, fmt.Errorf("recognizer %q: stand_in: %w", r.name, err)
	}
	if v == starlark.None {
		return nil, nil
	}
	st, ok := v.(*starlarkstruct.Struct)
	if !ok {
		return nil, fmt.Errorf("recognizer %q: stand_in() must return writes(...) or None, got %s", r.name, v.Type())
	}
	w := &Writes{Stdout: bool(attrOrNone(st, "stdout").Truth())}
	for name, list := range map[string]*[]string{"files": &w.Files, "includes": &w.Includes, "inputs": &w.Inputs} {
		if *list, err = goStringList(attrOrNone(st, name)); err != nil {
			return nil, fmt.Errorf("recognizer %q: %s: %w", r.name, name, err)
		}
	}
	if len(w.Files) == 0 && !w.Stdout {
		return nil, fmt.Errorf("recognizer %q: stand_in() returned no output", r.name)
	}
	return w, nil
}

// starlarkWrites is the builtin that stand_in() returns the result of.
func starlarkWrites(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var files, inputs, includes starlark.Value = starlark.None, starlark.None, starlark.None
	stdout := false
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "files?", &files, "inputs?", &inputs, "includes?", &includes, "stdout?", &stdout); err != nil {
		return nil, err
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"files": files, "inputs": inputs, "includes": includes, "stdout": starlark.Bool(stdout),
	}), nil
}

// starlarkOptions is the builtin that parses arguments like getopt_long() does.
// It returns a struct with the options, as a dictionary with a list of values
// for each, and the other arguments. If it doesn't know one, it returns None.
//
// Names have a colon if they take a value, or two if that is optional. An equals
// sign separates those that are the same: "o:=output:".
func starlarkOptions(_ *starlark.Thread, b *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	var arguments, known starlark.Value
	if err := starlark.UnpackArgs(b.Name(), args, kwargs, "args", &arguments, "known", &known); err != nil {
		return nil, err
	}
	argv, err := goStringList(arguments)
	if err != nil {
		return nil, err
	}
	names, err := goStringList(known)
	if err != nil {
		return nil, err
	}
	p := newOptionParser(names)
	if !p.parse(argv) {
		return starlark.None, nil
	}
	options := starlark.NewDict(len(p.order))
	for _, name := range p.order {
		if err := options.SetKey(starlark.String(name), stringsToStarlark(p.values[name])); err != nil {
			return nil, err
		}
	}
	return starlarkstruct.FromStringDict(starlarkstruct.Default, starlark.StringDict{
		"options": options, "others": stringsToStarlark(p.others),
	}), nil
}

type option struct {
	// name is the first one that an option has.
	name string
	// value is the number of colons.
	value int
}

type optionParser struct {
	known  map[string]option
	values map[string][]string
	order  []string
	others []string
}

func newOptionParser(names []string) *optionParser {
	p := &optionParser{known: map[string]option{}, values: map[string][]string{}}
	for _, same := range names {
		var first string
		for i, name := range strings.Split(same, "=") {
			bare := strings.TrimRight(name, ":")
			if i == 0 {
				first = bare
			}
			p.known[bare] = option{name: first, value: len(name) - len(bare)}
		}
	}
	return p
}

func (p *optionParser) add(name, value string) {
	if _, ok := p.values[name]; !ok {
		p.order = append(p.order, name)
	}
	p.values[name] = append(p.values[name], value)
}

// long finds an option by its name or an unambiguous abbreviation.
func (p *optionParser) long(name string) (option, bool) {
	if o, ok := p.known[name]; ok && len(name) > 1 {
		return o, true
	}
	matches := map[string]option{}
	for full, o := range p.known {
		if len(full) > 1 && strings.HasPrefix(full, name) {
			matches[o.name] = o
		}
	}
	for _, o := range matches {
		return o, len(matches) == 1
	}
	return option{}, false
}

func (p *optionParser) parse(args []string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--":
			p.others = append(p.others, args[i+1:]...)
			return true
		case strings.HasPrefix(a, "--"):
			name, value, hasValue := strings.Cut(a[2:], "=")
			o, ok := p.long(name)
			if !ok || hasValue && o.value == 0 {
				return false
			}
			if o.value == 1 && !hasValue {
				if i++; i == len(args) {
					return false
				}
				value = args[i]
			}
			p.add(o.name, value)
		case len(a) > 1 && a[0] == '-':
			for letters := a[1:]; letters != ""; {
				o, ok := p.known[letters[:1]]
				if !ok {
					return false
				}
				letters = letters[1:]
				value := ""
				if o.value > 0 {
					value, letters = letters, ""
					if value == "" && o.value == 1 {
						if i++; i == len(args) {
							return false
						}
						value = args[i]
					}
				}
				p.add(o.name, value)
			}
		default:
			p.others = append(p.others, a)
		}
	}
	return true
}
