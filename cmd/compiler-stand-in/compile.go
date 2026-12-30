package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// recipe tells how to create what a placeholder is for. It is stored by its
// digest, which the placeholder contains.
type recipe struct {
	// Driver is the path of the compiler driver.
	Driver string `json:"driver"`
	// Compiler is the path of the program that compiles, if it is an object.
	Compiler string `json:"compiler,omitempty"`
	// Machine has options of the driver that the assembler needs as well.
	Machine []string `json:"machine,omitempty"`
	// Linker is the path of the one that links, if it is anything else.
	Linker string `json:"linker,omitempty"`
	// Args has empty strings in the place of paths of outputs, and of Inputs.
	Args        []string `json:"args"`
	Output      int      `json:"output"`
	Directory   string   `json:"directory"`
	Environment []string `json:"environment"`
	// Inputs are files that the linker uses, by their index in Args.
	Inputs map[int]*input `json:"inputs,omitempty"`
}

// The marker is what placeholders contain, followed by the digest of a recipe.
const marker = "compiler-stand-in recipe "

var markers = regexp.MustCompile(marker + "([0-9a-f]{32})")

// store writes a recipe, and returns what placeholders contain to refer to it.
func (s *standIn) store(r *recipe) (string, error) {
	data, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	name := digest(data)
	path := s.state("recipes", name)
	if _, err := os.Stat(path); err == nil {
		return marker + name, nil
	}
	return marker + name, writeAtomically(path, data, 0o644)
}

func (s *standIn) load(name string) (*recipe, error) {
	data, err := os.ReadFile(s.state("recipes", name))
	if err != nil {
		return nil, err
	}
	r := &recipe{}
	return r, json.Unmarshal(data, r)
}

// compilation is an invocation of a program like cc1.
type compilation struct {
	args []string
	// output is the index of the path to write to, or -1.
	output int
	source string
	// preprocess is whether this only preprocesses.
	preprocess bool
	// assembly is whether the source is assembly code.
	assembly bool
	// dependencies are files to list the used headers in.
	dependencies []string
	// targets are what these say to depend on the headers.
	targets []string
	search  searchPath
	forced  []string
	// driver has the options of the compiler driver.
	driver []string
}

// separateArguments are the options of cc1 that are followed by another argument.
var separateArguments = map[string]bool{
	"-A": true, "-D": true, "-I": true, "-U": true, "-MD": true, "-MMD": true, "-MF": true, "-MQ": true, "-MT": true,
	"-aux-info": true, "-auxbase": true, "-auxbase-strip": true, "-dumpbase": true, "-dumpbase-ext": true, "-dumpdir": true,
	"-idirafter": true, "-imacros": true, "-imultiarch": true, "-imultilib": true, "-include": true, "-iprefix": true,
	"-iquote": true, "-isysroot": true, "-isystem": true, "-iwithprefix": true, "-iwithprefixbefore": true, "-o": true,
	"--param": true, "--output-pch": true, "-x": true,
}

func parseCompilation(args, driver []string) *compilation {
	c := &compilation{args: args, output: -1, driver: driver}
	var file string
	for i := 0; i < len(args); i++ {
		a, value := args[i], ""
		if separateArguments[a] && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch a {
		case "-o":
			c.output = i
		case "-E":
			c.preprocess = true
		case "-lang-asm":
			c.assembly = true
		case "-MD", "-MMD":
			file = value
		case "-MF":
			c.dependencies = append(c.dependencies, value)
		case "-MQ", "-MT":
			c.targets = append(c.targets, value)
		case "-include", "-imacros":
			c.forced = append(c.forced, value)
		case "-I", "-iquote", "-isystem", "-idirafter":
			c.search.add(a, value)
		default:
			if a == "-" || !strings.HasPrefix(a, "-") {
				c.source = a
			}
		}
	}
	if len(c.dependencies) == 0 && file != "" {
		c.dependencies = []string{file}
	}
	return c
}

// driverOptions returns the options that the compiler driver got, given how it
// passes these on: each in single quotes, in the syntax of a shell.
func driverOptions(quoted string) []string {
	var result []string
	var option strings.Builder
	inside, started := false, false
	for i := 0; i < len(quoted); i++ {
		switch c := quoted[i]; {
		case c == '\'':
			inside, started = !inside, true
		case inside:
			option.WriteByte(c)
		case c == '\\' && i+1 < len(quoted):
			i++
			option.WriteByte(quoted[i])
		case c == ' ' && started:
			result = append(result, option.String())
			option.Reset()
			started = false
		}
	}
	if started {
		result = append(result, option.String())
	}
	return result
}

func (c *compilation) hasDriverOption(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { return slices.Contains(c.driver, n) })
}

// yieldsObject is whether the driver has the output assembled.
func (c *compilation) yieldsObject() bool {
	return c.output >= 0 && c.source != "" && c.source != "-" && c.preprocess == c.assembly &&
		!c.hasDriverOption("-S", "-E", "-M", "-MM", "-fsyntax-only") &&
		!slices.ContainsFunc(c.args, func(a string) bool { return strings.HasPrefix(a, "--output-pch") }) &&
		!strings.HasSuffix(c.args[c.output], ".gch")
}

func (s *standIn) compile(args []string) error {
	c := parseCompilation(args, driverOptions(os.Getenv("COLLECT_GCC_OPTIONS")))
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	source := absolute(cwd, c.source)
	switch {
	case !s.isSource(source) || isTest(source):
	case c.preprocess && c.hasDriverOption("-M", "-MM") && s.isNarrowed(source):
		return s.listDependencies(c, cwd, source)
	case c.yieldsObject():
		return s.replaceObject(c, cwd, source)
	}
	if err := s.needSource(source); err != nil {
		return err
	}
	return s.runActual(args)
}

// isSource is whether a file is one of the project.
func (s *standIn) isSource(path string) bool {
	return s.root != "" && strings.HasPrefix(path, s.root+"/")
}

// isNarrowed is whether a file lacks its contents.
func (s *standIn) isNarrowed(path string) bool {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	relative, ok := strings.CutPrefix(path, s.root+"/")
	if !ok {
		return false
	}
	return s.narrowedSources()[relative]
}

// narrowedSources returns all sources that lack their contents.
func (s *standIn) narrowedSources() map[string]bool {
	if s.narrowed == nil {
		s.narrowed = map[string]bool{}
		if data, err := os.ReadFile(filepath.Join(s.directory, "narrowed")); err == nil {
			for _, name := range strings.Split(trimNewline(string(data)), "\n") {
				if name == "" {
					continue
				}
				s.narrowed[name] = true
			}
		}
	}
	return s.narrowed
}

// needSource fails if a file that is to be compiled lacks its contents.
func (s *standIn) needSource(path string) error {
	if !s.isNarrowed(path) {
		return nil
	}
	if err := appendLines(s.state("needed_sources"), strings.TrimPrefix(path, s.root+"/")); err != nil {
		return err
	}
	return fmt.Errorf("needs the contents of %s", path)
}

// replaceObject writes code for an object that is a placeholder.
func (s *standIn) replaceObject(c *compilation, cwd, source string) error {
	compiler, err := s.actual(s.program)
	if err != nil {
		return err
	}
	headers, err := s.headers(c, cwd, source)
	if err != nil {
		return err
	}
	driver, err := s.driverPath()
	if err != nil {
		return err
	}
	r := &recipe{
		Driver: driver, Compiler: compiler, Args: slices.Clone(c.args), Output: c.output, Directory: cwd,
		Environment: environment(os.Environ()),
	}
	for _, a := range c.driver {
		if hasAnyPrefix(a, "-m", "-Wa,", "--target=") {
			r.Machine = append(r.Machine, a)
		}
	}
	for i, a := range r.Args {
		if i == c.output {
			r.Args[i] = ""
		}
		if separateArguments[a] && hasAnyPrefix(a, "-MD", "-MMD", "-MF") && i+1 < len(r.Args) {
			// Compiling it later shouldn't touch these files.
			r.Args[i+1] = "/dev/null"
		}
	}
	for _, d := range slices.Concat(c.search.quote, c.search.normal) {
		r.Machine = append(r.Machine, "-I", d)
	}
	content, err := s.store(r)
	if err != nil {
		return err
	}
	for _, path := range c.dependencies {
		if err := os.WriteFile(absolute(cwd, path), dependencyRule(c, source, headers, s.root), 0o644); err != nil {
			return err
		}
	}
	// Allocated sections are what strip retains.
	code := fmt.Sprintf("\t.section\t.stand_in,\"a\",@progbits\n\t.asciz\t%q\n\t.section\t.note.GNU-stack,\"\",@progbits\n", content)
	if c.args[c.output] == "-" {
		_, err = os.Stdout.WriteString(code)
		return err
	}
	return os.WriteFile(absolute(cwd, c.args[c.output]), []byte(code), 0o644)
}

// listDependencies writes what the preprocessor does for the options -M and -MM.
func (s *standIn) listDependencies(c *compilation, cwd, source string) error {
	headers, err := s.headers(c, cwd, source)
	if err != nil {
		return err
	}
	rule := dependencyRule(c, source, headers, s.root)
	paths := c.dependencies
	if len(paths) == 0 && c.output >= 0 {
		paths = []string{c.args[c.output]}
	}
	if len(paths) == 0 || paths[0] == "-" {
		_, err = os.Stdout.Write(rule)
		return err
	}
	return os.WriteFile(absolute(cwd, paths[0]), rule, 0o644)
}

// dependencyRule returns the rule for make that says which headers a source uses.
func dependencyRule(c *compilation, source string, headers []string, root string) []byte {
	targets := c.targets
	if len(targets) == 0 {
		base := filepath.Base(source)
		targets = []string{strings.TrimSuffix(base, filepath.Ext(base)) + ".o"}
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s: %s", strings.Join(targets, " "), c.source)
	var phony []string
	for _, h := range headers {
		if strings.HasPrefix(h, root+"/") && !strings.ContainsAny(h, " #$:") {
			fmt.Fprintf(&b, " \\\n  %s", h)
			phony = append(phony, h)
		}
	}
	b.WriteString("\n")
	if slices.Contains(c.args, "-MP") {
		for _, h := range phony {
			fmt.Fprintf(&b, "%s:\n", h)
		}
	}
	return b.Bytes()
}
