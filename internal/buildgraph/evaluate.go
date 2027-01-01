// Package buildgraph finds out what BUILD files declare, without Bazel, and which headers
// the code of targets can't find.
//
// It doesn't load any rules. So it only knows attributes, and not what macros of other
// repositories declare.
package buildgraph

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/sstriker/buildstream-bazel/internal/buildfile"
)

// Rule is a target.
type Rule struct {
	Kind, Package string
	// Attributes has the strings in lists, and single ones. For a select() these are of
	// all its branches.
	Attributes map[string][]string
}

// evaluator evaluates the BUILD files below a directory.
type evaluator struct {
	root  string
	rules map[string]*Rule
	// files has all below root, and packages those of each, by the directory of its BUILD file.
	files    map[string]bool
	packages map[string][]string
	// loaded has the symbols of .bzl files.
	loaded map[string]starlark.StringDict
}

// options are what Bazel allows.
var options = &syntax.FileOptions{Set: true, GlobalReassign: true, TopLevelControl: true}

func (e *evaluator) evaluate() error {
	if err := filepath.WalkDir(e.root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		name, err := filepath.Rel(e.root, full)
		e.files[name] = true
		if path.Base(name) == buildfile.Name {
			e.packages[clean(path.Dir(name))] = nil
		}
		return err
	}); err != nil {
		return err
	}
	for file := range e.files {
		directory := e.packageOf(file)
		e.packages[directory] = append(e.packages[directory], file)
	}
	if !e.files[buildfile.Name] {
		delete(e.packages, "")
	}
	for directory := range e.packages {
		if _, err := e.run(path.Join(directory, buildfile.Name), e.thread(directory)); err != nil {
			return err
		}
	}
	return nil
}

// clean returns a path without "." for the root.
func clean(directory string) string {
	if directory = path.Clean(directory); directory == "." {
		return ""
	}
	return directory
}

// packageKey is for the package that a thread evaluates, whichever file has the function.
const packageKey = "package"

func (e *evaluator) thread(directory string) *starlark.Thread {
	thread := &starlark.Thread{Name: directory}
	thread.SetLocal(packageKey, directory)
	return thread
}

// run evaluates a file, and returns what it defines.
func (e *evaluator) run(name string, thread *starlark.Thread) (starlark.StringDict, error) {
	data, err := os.ReadFile(filepath.Join(e.root, name))
	if err != nil {
		return nil, err
	}
	file, err := options.Parse(name, decodeBytes(data), 0)
	if err != nil {
		return nil, err
	}
	predeclared := starlark.StringDict{}
	program, err := starlark.FileProgram(file, func(symbol string) bool {
		if starlark.Universe.Has(symbol) {
			return false
		}
		predeclared[symbol] = e.builtin(symbol)
		return true
	})
	if err != nil {
		return nil, err
	}
	imported := map[string][]string{}
	for _, statement := range file.Stmts {
		if load, ok := statement.(*syntax.LoadStmt); ok {
			for _, symbol := range load.From {
				imported[load.ModuleName()] = append(imported[load.ModuleName()], symbol.Name)
			}
		}
	}
	thread.Load = func(_ *starlark.Thread, module string) (starlark.StringDict, error) {
		return e.load(path.Dir(name), module, imported[module])
	}
	return program.Init(thread, predeclared)
}

var escape = regexp.MustCompile(`(?s)\\(?:[23][0-7]{2}|.)`)

// decodeBytes replaces escaped bytes of UTF-8, which Bazel allows and starlark-go doesn't.
func decodeBytes(data []byte) []byte {
	return escape.ReplaceAllFunc(data, func(match []byte) []byte {
		if len(match) != 4 || match[1] < '0' || match[1] > '9' {
			return match
		}
		value, err := strconv.ParseUint(string(match[1:]), 8, 8)
		if err != nil {
			return match
		}
		return []byte{byte(value)}
	})
}

// load returns the symbols of a file of the project, or ones that record calls.
func (e *evaluator) load(directory, module string, symbols []string) (starlark.StringDict, error) {
	if name := resolve(directory, module); !strings.HasPrefix(name, "@") {
		if _, ok := e.loaded[name]; !ok {
			if _, err := os.Stat(filepath.Join(e.root, name)); err == nil {
				loaded, err := e.run(name, e.thread(""))
				if err != nil {
					return nil, err
				}
				e.loaded[name] = loaded
			}
		}
		if loaded := e.loaded[name]; loaded != nil {
			return loaded, nil
		}
	}
	result := starlark.StringDict{}
	for _, symbol := range symbols {
		result[symbol] = e.recorder(symbol)
	}
	return result, nil
}

type function = func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error)

func (e *evaluator) builtin(symbol string) starlark.Value {
	functions := map[string]function{"glob": e.glob, "select": selectAll}
	if f, ok := functions[symbol]; ok {
		return starlark.NewBuiltin(symbol, f)
	}
	if symbol == "native" {
		return native{e}
	}
	return e.recorder(symbol)
}

// native is what .bzl files have the functions in that BUILD files have without loading them.
type native struct{ e *evaluator }

func (native) String() string                               { return "native" }
func (native) Type() string                                 { return "native" }
func (native) Freeze()                                      {}
func (native) Truth() starlark.Bool                         { return true }
func (native) Hash() (uint32, error)                        { return 0, nil }
func (n native) Attr(symbol string) (starlark.Value, error) { return n.e.builtin(symbol), nil }
func (native) AttrNames() []string                          { return nil }

// recorder returns a function that declares a target if it gets called with a name.
func (e *evaluator) recorder(kind string) starlark.Value {
	return starlark.NewBuiltin(kind, func(thread *starlark.Thread, _ *starlark.Builtin, _ starlark.Tuple, arguments []starlark.Tuple) (starlark.Value, error) {
		directory, _ := thread.Local(packageKey).(string)
		rule := &Rule{Kind: kind, Package: directory, Attributes: map[string][]string{}}
		for _, argument := range arguments {
			if values := stringsOf(argument[1]); len(values) > 0 {
				rule.Attributes[string(argument[0].(starlark.String))] = values
			}
		}
		if name := rule.Attributes["name"]; len(name) == 1 {
			e.rules[path.Join(directory, name[0])] = rule
		}
		return starlark.None, nil
	})
}

// stringsOf returns a string, or those in a list.
func stringsOf(value starlark.Value) []string {
	if s, ok := starlark.AsString(value); ok {
		return []string{s}
	}
	list, ok := value.(starlark.Sequence)
	if _, isDict := value.(*starlark.Dict); !ok || isDict {
		return nil
	}
	var result []string
	for item := range starlark.Elements(list) {
		if s, ok := starlark.AsString(item); ok {
			result = append(result, s)
		}
	}
	return result
}

// selectAll returns the lists of all branches as one, and otherwise the first branch.
func selectAll(_ *starlark.Thread, _ *starlark.Builtin, arguments starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
	if len(arguments) == 0 {
		return nil, fmt.Errorf("select() without branches")
	}
	branches, ok := arguments[0].(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("select() of a %s", arguments[0].Type())
	}
	var items []starlark.Value
	for _, branch := range branches.Items() {
		list, ok := branch[1].(*starlark.List)
		if !ok {
			return branch[1], nil
		}
		for item := range starlark.Elements(list) {
			items = append(items, item)
		}
	}
	return starlark.NewList(items), nil
}

func (e *evaluator) glob(thread *starlark.Thread, _ *starlark.Builtin, arguments starlark.Tuple, named []starlark.Tuple) (starlark.Value, error) {
	directory, _ := thread.Local(packageKey).(string)
	var include, exclude []string
	if len(arguments) > 0 {
		include = stringsOf(arguments[0])
	}
	for _, argument := range named {
		switch argument[0] {
		case starlark.String("include"):
			include = stringsOf(argument[1])
		case starlark.String("exclude"):
			exclude = stringsOf(argument[1])
		}
	}
	included, excluded := matcher(include), matcher(exclude)
	var items []starlark.Value
	for _, file := range e.packages[directory] {
		if name, _ := below(directory, file); included.MatchString(name) && !excluded.MatchString(name) {
			items = append(items, starlark.String(name))
		}
	}
	return starlark.NewList(items), nil
}

// packageOf returns the package that has a file.
func (e *evaluator) packageOf(file string) string {
	directory := clean(path.Dir(file))
	for directory != "" && !e.files[path.Join(directory, buildfile.Name)] {
		directory = clean(path.Dir(directory))
	}
	return directory
}

// below returns the path of a file relative to a directory that has it.
func below(directory, file string) (string, bool) {
	if directory == "" {
		return file, true
	}
	return strings.CutPrefix(file, directory+"/")
}

// matcher returns an expression for paths that match any of some patterns of glob().
func matcher(patterns []string) *regexp.Regexp {
	expressions := make([]string, len(patterns))
	for i, pattern := range patterns {
		expression := regexp.QuoteMeta(pattern)
		expression = strings.ReplaceAll(expression, `\*\*/`, `(?:.*/)?`)
		expression = strings.ReplaceAll(expression, `\*\*`, `.*`)
		expressions[i] = strings.ReplaceAll(expression, `\*`, `[^/]*`)
	}
	return regexp.MustCompile(`\A(?:` + strings.Join(expressions, "|") + `)\z`)
}

// resolve returns the path of what a label refers to, and "@<repository>//" before that if it
// is of another one.
func resolve(directory, label string) string {
	repository, rest, absolute := strings.Cut(label, "//")
	if !absolute || repository != "" && repository[0] != '@' {
		if strings.HasPrefix(label, "@") {
			return label + "//" + strings.TrimLeft(label, "@")
		}
		return path.Join(directory, strings.TrimPrefix(label, ":"))
	}
	directory, name, ok := strings.Cut(rest, ":")
	if !ok {
		name = path.Base(rest)
	}
	full := path.Join(directory, name)
	if repository == "" {
		return full
	}
	return repository + "//" + full
}
