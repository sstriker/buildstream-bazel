package buildfile

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

// limits are the maximum sizes of a file, and of a function in there.
type limits struct {
	file, function int
}

// universal is what .bzl files have as well. They have anything else as part of native.
var universal = map[string]bool{
	"Label": true, "all": true, "any": true, "dict": true, "len": true, "list": true, "range": true,
	"select": true, "sorted": true, "str": true, "tuple": true,
}

var headerExtensions = []string{".def", ".h", ".hh", ".hpp", ".hxx", ".inc", ".inl", ".ipp"}

// Compact makes the BUILD file of a directory smaller if it is too large, without changing
// what it declares.
//
// Bonanza rejects those that are larger than 1 MiB. The converter can exceed that for
// projects that have many targets sharing the same headers, or that download sources while
// being configured.
func Compact(directory string) error {
	return compact(directory, limits{file: 1 << 20, function: 1 << 18})
}

func compact(directory string, maximum limits) error {
	name := filepath.Join(directory, Name)
	for _, step := range []func(string, *source) error{share, outline, moveTargets} {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if len(data) <= maximum.file {
			continue
		}
		s, err := newSource(name, data, maximum)
		if err == nil {
			err = step(directory, s)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

type edit struct {
	begin, end  int
	replacement string
}

// source is a BUILD file that gets edited.
type source struct {
	name string
	data []byte
	// calls are those at the top level, including load statements.
	calls     []build.Expr
	variables map[string]bool
	edits     []edit
	maximum   limits
}

func newSource(name string, data []byte, maximum limits) (*source, error) {
	file, err := build.ParseBuild(name, data)
	if err != nil {
		return nil, err
	}
	s := &source{name: name, data: data, variables: map[string]bool{}, maximum: maximum}
	for _, statement := range file.Stmt {
		switch statement := statement.(type) {
		case *build.CallExpr, *build.LoadStmt:
			s.calls = append(s.calls, statement)
		case *build.AssignExpr:
			if variable, ok := statement.LHS.(*build.Ident); ok {
				s.variables[variable.Name] = true
			}
		}
	}
	if len(s.calls) == 0 {
		return nil, errors.New("there are no rules")
	}
	return s, nil
}

func begin(e build.Expr) int {
	start, _ := e.Span()
	return start.Byte
}

func end(e build.Expr) int {
	_, end := e.Span()
	return end.Byte
}

func (s *source) replace(e build.Expr, replacement string) {
	s.edits = append(s.edits, edit{begin(e), end(e), replacement})
}

func (s *source) insert(position int, text string) {
	s.edits = append(s.edits, edit{position, position, text})
}

func (s *source) text(e build.Expr) string {
	return string(s.data[begin(e):end(e)])
}

func (s *source) result() []byte {
	slices.SortStableFunc(s.edits, func(a, b edit) int {
		return cmp.Or(cmp.Compare(a.begin, b.begin), cmp.Compare(a.end, b.end))
	})
	var result bytes.Buffer
	position := 0
	for _, e := range s.edits {
		result.Write(s.data[position:e.begin])
		result.WriteString(e.replacement)
		position = e.end
	}
	result.Write(s.data[position:])
	return result.Bytes()
}

// children returns what an expression consists of.
func children(e build.Expr) []build.Expr {
	switch e := e.(type) {
	case *build.CallExpr:
		return append([]build.Expr{e.X}, e.List...)
	case *build.AssignExpr:
		// This is an argument, of which the name isn't a variable.
		return []build.Expr{e.RHS}
	case *build.ListExpr:
		return e.List
	case *build.SetExpr:
		return e.List
	case *build.TupleExpr:
		return e.List
	case *build.DictExpr:
		var keys, values []build.Expr
		for _, entry := range e.List {
			keys, values = append(keys, entry.Key), append(values, entry.Value)
		}
		return append(keys, values...)
	case *build.ParenExpr:
		return []build.Expr{e.X}
	case *build.BinaryExpr:
		return []build.Expr{e.X, e.Y}
	case *build.UnaryExpr:
		return []build.Expr{e.X}
	case *build.ConditionalExpr:
		return []build.Expr{e.Test, e.Then, e.Else}
	case *build.DotExpr:
		return []build.Expr{e.X}
	case *build.IndexExpr:
		return []build.Expr{e.X, e.Y}
	}
	return nil
}

// walk returns an expression and all that is in there, those that are less deep first.
func walk(e build.Expr) []build.Expr {
	result := []build.Expr{e}
	for i := 0; i < len(result); i++ {
		result = append(result, children(result[i])...)
	}
	return result
}

// function returns the name of what gets called, if that is a variable.
func function(e build.Expr) string {
	switch e := e.(type) {
	case *build.LoadStmt:
		return "load"
	case *build.CallExpr:
		if name, ok := e.X.(*build.Ident); ok {
			return name.Name
		}
	}
	return ""
}

// arguments returns those of a call that have a name.
func arguments(e build.Expr) []*build.AssignExpr {
	call, ok := e.(*build.CallExpr)
	if !ok {
		return nil
	}
	var result []*build.AssignExpr
	for _, argument := range call.List {
		if assignment, ok := argument.(*build.AssignExpr); ok {
			result = append(result, assignment)
		}
	}
	return result
}

func argumentName(a *build.AssignExpr) string {
	return a.LHS.(*build.Ident).Name
}

func argument(e build.Expr, name string) build.Expr {
	for _, a := range arguments(e) {
		if argumentName(a) == name {
			return a.RHS
		}
	}
	return nil
}

var escapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\t", `\t`, "\r", `\r`)

// Quote returns a string literal.
func Quote(value string) string {
	return `"` + escapes.Replace(value) + `"`
}

// QuoteList returns a list of these, for the value of an attribute.
func QuoteList(values []string) string {
	var result strings.Builder
	result.WriteString("[\n")
	for _, value := range values {
		result.WriteString("        " + Quote(value) + ",\n")
	}
	result.WriteString("    ]")
	return result.String()
}

// create writes a file that shouldn't exist.
func create(directory, name, contents string) error {
	full := filepath.Join(directory, name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fs.FileMode(0o644))
	if err != nil {
		return err
	}
	_, err = file.WriteString(contents)
	return errors.Join(err, file.Close())
}

// listKey identifies a list of strings, which have no such characters.
func listKey(values []string) string {
	return strings.Join(values, "\x00")
}

// outline moves long and repeated lists to .bzl files, none of which are too large.
func outline(directory string, s *source) error {
	type list struct {
		e      build.Expr
		values []string
	}
	var lists []list
	// GCC has over a thousand targets that repeat short lists, such as flags.
	count := map[string]int{}
	for _, call := range s.calls {
		for _, e := range walk(call) {
			if values, _ := stringList(e); len(values) > 1 {
				lists = append(lists, list{e, values})
				count[listKey(values)]++
			}
		}
	}
	type file struct {
		definitions strings.Builder
		symbols     []string
	}
	names, files := map[string]string{}, []*file{}
	for _, l := range lists {
		key := listKey(l.values)
		if len(l.values) < 10 && count[key] == 1 {
			continue
		}
		if names[key] == "" {
			names[key] = fmt.Sprintf("LIST_%d", len(names))
			definition := names[key] + " = " + QuoteList(l.values) + "\n"
			if len(files) == 0 || files[len(files)-1].definitions.Len()+len(definition) > s.maximum.file {
				files = append(files, &file{})
			}
			last := files[len(files)-1]
			last.definitions.WriteString(definition)
			last.symbols = append(last.symbols, names[key])
		}
		s.replace(l.e, names[key])
	}
	loads := ""
	for i, f := range files {
		name := fmt.Sprintf("lists_%d.bzl", i)
		if err := create(directory, name, f.definitions.String()); err != nil {
			return err
		}
		quoted := []string{Quote(":" + name)}
		for _, symbol := range f.symbols {
			quoted = append(quoted, Quote(symbol))
		}
		loads += "load(" + strings.Join(quoted, ", ") + ")\n"
	}
	s.insert(begin(s.calls[0]), loads)
	return os.WriteFile(s.name, s.result(), 0o644)
}

// share has targets share lists of headers, and copies large files instead of writing them.
func share(directory string, s *source) error {
	copies, err := s.copyLargeFiles(directory)
	if err != nil {
		return err
	}
	inserted := s.shareHeaders()
	// Variables have to follow load() and package().
	var prologue []build.Expr
	for _, call := range s.calls {
		if name := function(call); name == "load" || name == "package" {
			prologue = append(prologue, call)
		}
	}
	if len(prologue) == 0 {
		return errors.New("there is no load statement")
	}
	s.insert(end(prologue[len(prologue)-1]), inserted)
	if copies {
		s.insert(begin(prologue[0]), "load(\"@bazel_skylib//rules:copy_file.bzl\", \"copy_file\")\n")
	}
	return os.WriteFile(s.name, s.result(), 0o644)
}

// copyLargeFiles lets write_file() with large contents copy a file instead.
func (s *source) copyLargeFiles(directory string) (bool, error) {
	copies := false
	for _, call := range s.calls {
		content, ok := stringList(argument(call, "content"))
		size := 0
		for _, line := range content {
			size += len([]rune(line))
		}
		if function(call) != "write_file" || !ok || size < 4096 || stringValue(argument(call, "newline")) == "windows" {
			continue
		}
		contents := stringValue(argument(call, "out")) + ".contents"
		if err := create(directory, contents, strings.Join(content, "\n")); err != nil {
			return false, err
		}
		s.replace(call.(*build.CallExpr).X, "copy_file")
		for _, a := range arguments(call) {
			switch argumentName(a) {
			case "content":
				s.replace(a, "src = "+Quote(contents))
			case "newline":
				s.replace(a, "allow_symlink = False")
			}
		}
		copies = true
	}
	return copies, nil
}

func hasHeaderExtension(name string) bool {
	return slices.ContainsFunc(headerExtensions, func(extension string) bool { return strings.HasSuffix(name, extension) })
}

// shareHeaders moves headers that multiple targets have in common to variables, and returns
// their definitions. Unlike that of sources, the order of headers has no meaning.
func (s *source) shareHeaders() string {
	type list struct {
		e               build.Expr
		headers, others []string
	}
	var lists []list
	count := map[string]int{}
	for _, call := range s.calls {
		for _, a := range arguments(call) {
			values, _ := stringList(a.RHS)
			if name := argumentName(a); len(values) == 0 || name != "hdrs" && name != "srcs" && name != "textual_hdrs" {
				continue
			}
			l := list{e: a.RHS}
			for _, value := range values {
				if hasHeaderExtension(value) {
					l.headers = append(l.headers, value)
				} else {
					l.others = append(l.others, value)
				}
			}
			lists = append(lists, l)
			count[listKey(l.headers)]++
		}
	}
	names, definitions := map[string]string{}, ""
	for _, l := range lists {
		key := listKey(l.headers)
		if len(l.headers) < 20 || count[key] == 1 {
			continue
		}
		if names[key] == "" {
			names[key] = fmt.Sprintf("_HEADERS_%d", len(names))
			definitions += "\n\n" + names[key] + " = " + QuoteList(l.headers)
		}
		if len(l.others) > 0 {
			s.replace(l.e, QuoteList(l.others)+" + "+names[key])
		} else {
			s.replace(l.e, names[key])
		}
	}
	return definitions
}

var emptyLines = regexp.MustCompile(`\n{3,}`)

// moveTargets moves targets to functions in .bzl files, which may be larger.
//
// Linux has thousands of targets that don't have much in common.
func moveTargets(directory string, s *source) error {
	loaded, imports := map[string]bool{}, ""
	for _, call := range s.calls {
		if load, ok := call.(*build.LoadStmt); ok {
			imports += s.text(load) + "\n"
			for _, symbol := range load.To {
				loaded[symbol.Name] = true
			}
		}
	}
	var functions []string
	size := s.maximum.function
	for _, call := range s.calls {
		if name := function(call); name == "" || name == "load" || name == "package" || argument(call, "name") == nil {
			continue
		}
		text, ok := s.forFunction(call, loaded)
		if !ok {
			continue
		}
		if size+len(text) > s.maximum.function {
			functions = append(functions, "")
			size = 0
		}
		functions[len(functions)-1] += "    " + text + "\n"
		size += len(text)
		s.replace(call, "")
	}
	loads, calls := "", ""
	for i, body := range functions {
		if err := create(directory, fmt.Sprintf("targets_%d.bzl", i), fmt.Sprintf("%s\ndef targets_%d():\n%s", imports, i, body)); err != nil {
			return err
		}
		loads += fmt.Sprintf("load(\":targets_%d.bzl\", \"targets_%d\")\n", i, i)
		calls += fmt.Sprintf("targets_%d()\n", i)
	}
	text := strings.TrimRight(emptyLines.ReplaceAllString(string(s.result()), "\n\n"), "\n")
	return os.WriteFile(s.name, []byte(loads+text+"\n\n"+calls), 0o644)
}

// forFunction returns the text of a call for use in a function of a .bzl file. The other
// result is false if it can't be there.
func (s *source) forFunction(call build.Expr, loaded map[string]bool) (string, bool) {
	var offsets []int
	for _, e := range walk(call) {
		switch e := e.(type) {
		case *build.Comprehension, *build.LambdaExpr:
			return "", false
		case *build.Ident:
			if loaded[e.Name] || universal[e.Name] || isConstant(e) {
				continue
			}
			if s.variables[e.Name] {
				return "", false
			}
			offsets = append(offsets, begin(e)-begin(call))
		}
	}
	text := s.text(call)
	slices.Sort(offsets)
	for _, offset := range slices.Backward(offsets) {
		text = text[:offset] + "native." + text[offset:]
	}
	return text, true
}
