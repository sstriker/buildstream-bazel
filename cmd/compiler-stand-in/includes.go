package main

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/macros"
)

// searchPath has the directories in which the compiler looks for headers.
type searchPath struct {
	quote, normal, system, after []string
}

func (p *searchPath) add(option, directory string) {
	switch option {
	case "-iquote":
		p.quote = append(p.quote, directory)
	case "-I":
		p.normal = append(p.normal, directory)
	case "-isystem":
		p.system = append(p.system, directory)
	case "-idirafter":
		p.after = append(p.after, directory)
	}
}

// explicit returns the directories that options specify.
func (p *searchPath) explicit() []string {
	return slices.Concat(p.quote, p.normal, p.system, p.after)
}

// includedName is what follows #include, or what a macro stands for that may be
// used by one.
type includedName struct {
	name string
	// quoted is whether it can be relative to the file itself.
	quoted bool
	// defined is whether a macro stands for it.
	defined bool
	// computed is whether #include has a macro instead of a name. Any that is defined can be
	// the one, also in another file.
	computed bool
	// macro is the one that stands for it, or what #include has if this is computed.
	macro string
}

// includedNames returns the names of the files that code may include. There is a
// lot of it, and this is what takes most of the time, so it only considers lines
// that have a #.
func includedNames(body []byte) []includedName {
	var result []includedName
	for start := 0; ; {
		offset := bytes.IndexByte(body[start:], '#')
		if offset < 0 {
			return result
		}
		offset += start
		end := len(body)
		if length := bytes.IndexByte(body[offset:], '\n'); length >= 0 {
			end = offset + length
		}
		first := bytes.LastIndexByte(body[start:offset], '\n') + 1 + start
		if len(bytes.TrimLeft(body[first:offset], " \t")) == 0 {
			if name, ok := parseDirective(body[offset+1 : end]); ok {
				result = append(result, name)
			}
		}
		start = end
	}
}

func parseDirective(line []byte) (includedName, bool) {
	line = bytes.TrimLeft(line, " \t")
	word := len(line)
	if i := bytes.IndexAny(line, " \t\"<"); i >= 0 {
		word = i
	}
	value := bytes.TrimLeft(line[word:], " \t")
	defined, macro := false, ""
	switch string(line[:word]) {
	case "include", "include_next", "import":
		if len(value) > 0 && (value[0] == '_' || unicode.IsLetter(rune(value[0]))) {
			return includedName{computed: true, macro: string(value)}, true
		}
	case "define":
		defined = true
		i := bytes.IndexAny(value, " \t")
		if i < 0 {
			return includedName{}, false
		}
		macro, value = string(value[:i]), bytes.TrimLeft(value[i:], " \t")
	default:
		return includedName{}, false
	}
	if len(value) < 3 || value[0] != '"' && value[0] != '<' {
		return includedName{}, false
	}
	closing := byte('"')
	if value[0] == '<' {
		closing = '>'
	}
	length := bytes.IndexByte(value[1:], closing)
	if length < 1 {
		return includedName{}, false
	}
	return includedName{name: string(value[1 : length+1]), quoted: closing == '"', defined: defined, macro: macro}, true
}

// headers returns the files that code may include, directly or by way of others.
// This does not consider conditions, so it can have more than what gets used. It
// opens all of them, and the source, for build-tracer to notice.
//
// The other result is the directories that have to exist for paths with "..".
func (s *standIn) headers(c *compilation, cwd, source string) (result, through []string, err error) {
	defaults, err := s.defaultDirectories(c.args)
	if err != nil {
		return nil, nil, err
	}
	h := &headerSearch{
		cwd: cwd, defaults: defaults, directories: c.search.explicit(), queue: []string{source}, root: s.root, files: &s.files,
		passed: map[string]bool{}, searched: map[string]bool{},
	}
	h.pass(cwd, c.source)
	for _, d := range h.directories {
		h.pass(cwd, d)
	}
	for _, name := range c.forced {
		h.findNextTo(cwd, name)
	}
	for _, m := range c.macros {
		if included, ok := parseDirective([]byte("define " + strings.Replace(m, "=", " ", 1))); ok {
			h.include(cwd, included)
		}
	}
	built := newBuiltNames(c.macros)
	seen := map[string]bool{}
	var read []string
	for len(h.queue) > 0 || built.include(h) {
		if len(h.queue) == 0 {
			continue
		}
		path := h.queue[0]
		h.queue = h.queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		body, unlisted, err := s.readHeader(path)
		if unlisted {
			read = append(read, path)
		}
		if err != nil {
			if path == source {
				return nil, nil, err
			}
			continue
		}
		if path != source {
			result = append(result, path)
		}
		names := includedNames(body)
		built.add(filepath.Dir(path), body, names)
		for _, included := range names {
			h.include(filepath.Dir(path), included)
		}
	}
	return result, h.through, s.reportRead(h.through, read)
}

// builtNames finds the names of files that macros build from others.
type builtNames struct {
	options []string
	code    [][]byte
	// simple has the macros that stand for a name by themselves.
	simple map[string]bool
	// computed has the directories that files are in with an #include, by what that has.
	computed map[string][]string
	// done is how much code there was the last time.
	done int
}

func newBuiltNames(options []string) *builtNames {
	return &builtNames{options: options, simple: map[string]bool{}, computed: map[string][]string{}}
}

func (b *builtNames) add(directory string, code []byte, names []includedName) {
	b.code = append(b.code, code)
	hasComputed := false
	for _, n := range names {
		hasComputed = hasComputed || n.computed
		if n.defined {
			b.simple[n.macro] = true
		}
	}
	if !hasComputed {
		return
	}
	for _, expression := range macros.Includes(code) {
		if !slices.Contains(b.computed[expression], directory) {
			b.computed[expression] = append(b.computed[expression], directory)
		}
	}
}

// include has the search find the files with these names. It returns false if there is no
// code since the last time. Few projects do this, so it only looks at definitions then.
func (b *builtNames) include(h *headerSearch) bool {
	if b.done == len(b.code) {
		return false
	}
	b.done = len(b.code)
	var definitions macros.Definitions
	for _, expression := range slices.Sorted(maps.Keys(b.computed)) {
		if b.simple[expression] {
			continue
		}
		if definitions == nil {
			definitions = macros.Definitions{}
			for _, o := range b.options {
				definitions.AddLine("#define " + strings.Replace(o, "=", " ", 1))
			}
			for _, code := range b.code {
				definitions.Add(code)
			}
		}
		for _, name := range definitions.Names(expression) {
			for _, directory := range b.computed[expression] {
				h.include(directory, includedName{name: name[1 : len(name)-1], quoted: name[0] == '"'})
			}
		}
	}
	return true
}

// reportRead tells --read-lists of build-tracer which files this read. The list is the one that
// recipes refer to, unless some lack their contents.
func (s *standIn) reportRead(through, read []string) error {
	name, err := s.storeList(append(slices.Clone(through), read...))
	if err != nil {
		return err
	}
	f, err := os.Open(s.state("headers", name))
	if err != nil {
		return err
	}
	return f.Close()
}

// headerSearch finds the files that code may include.
type headerSearch struct {
	cwd, root string
	// defaults are the directories that the compiler searches by itself.
	defaults []string
	// directories are those that the project specifies. Any can be the one: code uses
	// #include_next for the others, and order depends on the kind of option.
	directories []string
	macros      macroIncludes
	// queue has what got found and still has to be read.
	queue []string
	// through is the directories that have to exist for paths with "..".
	through          []string
	passed, searched map[string]bool
	files            *directories
}

func (h *headerSearch) pass(directory, name string) {
	for _, d := range parents(directory, name) {
		if !h.passed[d] {
			h.passed[d] = true
			h.through = append(h.through, d+"/")
		}
	}
}

// locate returns the path of a file, or nothing if there is none. The system only finds one
// by a path with ".." if the directories before that exist. The C library has different files
// that differ by just that.
func (h *headerSearch) locate(directory, name string) string {
	directory = absolute(h.cwd, directory)
	if !h.files.isFile(directory, name) {
		return ""
	}
	return filepath.Join(directory, name)
}

// find searches the directories that do not depend on the file that has the name.
func (h *headerSearch) find(name string) {
	if h.searched[name] {
		return
	}
	h.searched[name] = true
	if filepath.IsAbs(name) {
		// Macros can also have the path of a device, or one below /proc.
		if hasAnyPrefix(name, h.root+"/", "/usr/include/") && h.locate("/", name) != "" {
			h.queue = append(h.queue, name)
		}
		return
	}
	for _, d := range h.directories {
		if path := h.locate(d, name); path != "" {
			h.queue = append(h.queue, path)
			h.pass(absolute(h.cwd, d), name)
		}
	}
	for _, d := range h.defaults {
		if path := h.locate(d, name); path != "" {
			h.queue = append(h.queue, path)
			return
		}
	}
}

func (h *headerSearch) findNextTo(directory, name string) {
	if path := h.locate(directory, name); !filepath.IsAbs(name) && path != "" {
		h.queue = append(h.queue, path)
		h.pass(directory, name)
	}
	h.find(name)
}

// include finds what a file in a directory includes.
func (h *headerSearch) include(directory string, included includedName) {
	for _, n := range h.macros.add(directory, included) {
		h.findNextTo(n.path, n.name)
	}
	switch {
	case included.computed:
	case included.quoted:
		h.findNextTo(directory, included.name)
	default:
		h.find(included.name)
	}
}

// macroIncludes has the names that macros stand for, and the directories of files that include
// what a macro stands for. The compiler looks there, rather than next to the definition.
type macroIncludes struct {
	names, directories []string
}

type nextTo struct{ path, name string }

// add returns the combinations that this adds.
func (m *macroIncludes) add(directory string, included includedName) []nextTo {
	var result []nextTo
	switch {
	case included.computed && !slices.Contains(m.directories, directory):
		m.directories = append(m.directories, directory)
		for _, name := range m.names {
			result = append(result, nextTo{directory, name})
		}
	case included.defined && included.quoted && !slices.Contains(m.names, included.name):
		m.names = append(m.names, included.name)
		for _, d := range m.directories {
			result = append(result, nextTo{d, included.name})
		}
	}
	return result
}

// parents returns the directories that a path goes through and leaves again. They have to
// exist for the system to find the file.
func parents(directory, name string) []string {
	if filepath.IsAbs(name) {
		directory = "/"
	}
	var result []string
	current := directory
	for _, part := range strings.Split(name, "/") {
		if part == ".." {
			result = append(result, current)
		}
		current = filepath.Join(current, part)
	}
	return result
}

// readCode returns the contents of a file. Those that lack them, or would, get listed
// in state/opened, and opened in a way that build-tracer ignores. That way, a trace
// only has the ones that something else reads, which needs the contents.
func (s *standIn) readCode(path string) ([]byte, error) {
	if !s.canLackContents(path) {
		return os.ReadFile(path)
	}
	if err := appendLines(s.state("opened"), strings.TrimPrefix(path, s.root+"/")); err != nil {
		return nil, err
	}
	// The other flag tells --out-processes of build-tracer that it only reads.
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (s *standIn) canLackContents(path string) bool {
	resolved := s.resolve(path)
	return s.narrowedSources()[resolved] || s.keptSources()[resolved]
}

// readHeader is a readCode() that also returns whether reportRead() has to tell about the file.
// Compiling a single file takes hundreds.
func (s *standIn) readHeader(path string) (body []byte, unlisted bool, err error) {
	if s.canLackContents(path) {
		body, err = s.readCode(path)
		return body, false, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DSYNC, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	body, err = io.ReadAll(f)
	return body, true, err
}

// defaultDirectories returns where the compiler looks without being told to.
func (s *standIn) defaultDirectories(args []string) ([]string, error) {
	for _, a := range args {
		if a == "-nostdinc" {
			return nil, nil
		}
	}
	compiler, err := s.actual(s.program)
	if err != nil {
		return nil, err
	}
	// Without the option, a compiler that has no such directories yet fails, as it doesn't
	// find stdc-predef.h. That is the one that GCC builds its first libraries with.
	command := []string{compiler, "-E", "-quiet", "-v", "-ffreestanding"}
	for i, a := range args {
		if hasAnyPrefix(a, "-isysroot", "-imultiarch", "-imultilib", "-iprefix") && i+1 < len(args) {
			command = append(command, a, args[i+1])
		}
	}
	var variables []string
	for _, v := range environment(os.Environ()) {
		if hasAnyPrefix(v, "CPATH=", "C_INCLUDE_PATH=", "CPLUS_INCLUDE_PATH=", "OBJC_INCLUDE_PATH=", "GCC_EXEC_PREFIX=", "LD_LIBRARY_PATH=") {
			variables = append(variables, v)
		}
	}
	output, err := s.cached(strings.Join(append(command, variables...), "\x00"), func() ([]byte, error) {
		run := exec.Command(command[0], append(command[1:], "/dev/null", "-o", "/dev/null")...)
		run.Env = variables
		output, err := run.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%s: %w: %s", compiler, err, output)
		}
		return output, err
	})
	if err != nil {
		return nil, err
	}
	_, list, _ := strings.Cut(string(output), "#include <...> search starts here:\n")
	list, _, _ = strings.Cut(list, "End of search list.")
	return strings.Fields(list), nil
}
