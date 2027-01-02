package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// invocation is one of the linker.
type invocation struct {
	args []string
	// output is the index of the path to write to, or -1.
	output int
	shared bool
	// partial is whether the output is an object.
	partial bool
	soname  string
	// files has the paths of inputs, by index.
	files map[int]string
	// mapped is the index of the path that the linker describes the output at, or zero, and
	// mapPrefix what precedes it in that argument.
	mapped    int
	mapPrefix string
	// selects has the indexes of inputs of which it only uses the members it needs, if any.
	selects map[int]bool
	// missing has the libraries that don't exist.
	missing []string
	// search has the options for where the output looks for libraries.
	search []string
	// directories are those to look for libraries in.
	directories []string
	// others are paths that options refer to, if there is a file.
	others []string
}

// linkerOptions are those that are followed by another argument.
var linkerOptions = map[string]bool{
	"-A": true, "-a": true, "-b": true, "-c": true, "-e": true, "-F": true, "-f": true, "-G": true, "-h": true, "-I": true,
	"-L": true, "-l": true, "-m": true, "-Map": true, "-o": true, "-P": true, "-plugin": true, "-plugin-opt": true, "-R": true,
	"-rpath": true, "-rpath-link": true, "-soname": true, "-T": true, "-Tbss": true, "-Tdata": true, "-Ttext": true,
	"-Ttext-segment": true, "-u": true, "-Y": true, "-y": true, "-z": true, "-assert": true, "-auxiliary": true,
	"-defsym": true, "-dynamic-linker": true, "-dynamic-list": true, "-entry": true, "-exclude-libs": true, "-filter": true,
	"-fini": true, "-format": true, "-init": true, "-just-symbols": true, "-library": true, "-library-path": true,
	"-oformat": true, "-output": true, "-retain-symbols-file": true, "-script": true, "-section-start": true,
	"-trace-symbol": true, "-undefined": true, "-version-script": true, "-wrap": true,
}

// namesNoFile has the options whose argument isn't a file that the linker reads.
var namesNoFile = map[string]bool{
	"-h": true, "-l": true, "-library": true, "-Map": true, "-o": true, "-output": true, "-soname": true,
}

func parseInvocation(args []string, cwd string) *invocation {
	l := &invocation{args: args, output: -1, files: map[int]string{}, selects: map[int]bool{}}
	static, whole := false, false
	library := func(i int, name string) {
		if path := findLibrary(name, l.directories, static, cwd); path != "" {
			l.files[i] = path
		} else {
			l.missing = append(l.missing, name)
		}
	}
	// Libraries may precede the directories to search.
	for i, a := range args {
		if directory, ok := strings.CutPrefix(a, "-L"); ok {
			if directory == "" && i+1 < len(args) {
				directory = args[i+1]
			}
			l.directories = append(l.directories, directory)
		}
	}
	for i := 0; i < len(args); i++ {
		// Long options may have one or two dashes.
		original := args[i]
		a := original
		if strings.HasPrefix(a, "--") && a != "--" {
			a = a[1:]
		}
		a, value, joined := strings.Cut(a, "=")
		if !joined && linkerOptions[a] && i+1 < len(args) {
			i++
			value = args[i]
		}
		if value != "" && !namesNoFile[a] {
			l.others = append(l.others, absolute(cwd, value))
		}
		switch a {
		case "-o", "-output":
			l.output = i
		case "-shared", "-Bshareable":
			l.shared = true
		case "-r", "-relocatable":
			l.partial = true
		case "-static", "-Bstatic", "-dn", "-non_shared":
			static = true
		case "-Bdynamic", "-dy", "-call_shared":
			static = false
		case "-soname", "-h":
			l.soname = value
		case "-rpath":
			l.search = append(l.search, a, value)
		case "-enable-new-dtags", "-disable-new-dtags":
			l.search = append(l.search, a)
		case "-Map":
			l.mapped, l.mapPrefix = i, strings.TrimSuffix(args[i], value)
		case "-whole-archive":
			whole = true
		case "-no-whole-archive":
			whole = false
		case "-l", "-library":
			library(i, value)
		default:
			if name, ok := strings.CutPrefix(original, "-l"); ok {
				library(i, name)
			} else if !strings.HasPrefix(original, "-") {
				l.files[i] = absolute(cwd, original)
			}
		}
		l.selects[i] = !whole
	}
	return l
}

// maximumExpansions is how deep scripts can refer to others.
const maximumExpansions = 10

// parseLink parses arguments, after replacing the project's own scripts in these.
func (s *standIn) parseLink(args []string, cwd string) *invocation {
	l := parseInvocation(args, cwd)
	for range maximumExpansions {
		expanded := s.expandScripts(l, cwd)
		if expanded == nil {
			break
		}
		l = parseInvocation(expanded, cwd)
	}
	return l
}

// expandScripts returns the arguments with inputs of the project's own scripts in the place of
// these, which has the same meaning. It returns nil if there are none.
func (s *standIn) expandScripts(l *invocation, cwd string) []string {
	args, following := slices.Clone(l.args), map[int][]string{}
	for i, path := range l.files {
		// The name of a library can be an argument of its own.
		if absolute(cwd, args[i]) != path && !strings.HasPrefix(args[i], "-") || !s.isBuilt(path) {
			continue
		}
		if inputs := l.scriptInputs(path, cwd); len(inputs) > 0 {
			args[i], following[i] = inputs[0], inputs[1:]
		}
	}
	if len(following) == 0 {
		return nil
	}
	return units.InsertAfter(args, following)
}

var (
	scriptComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	scriptToken   = regexp.MustCompile(`[()]|[^\s,()]+`)
)

// scriptInputs returns arguments with the meaning of a linker script that only lists inputs, or
// nil if it is something else. Libtool writes one if a command would get long, and GCC for
// libraries that come with another one.
func (l *invocation) scriptInputs(path, cwd string) []string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.HasPrefix(data, []byte("\x7fELF")) || units.IsArchive(data) {
		return nil
	}
	data = scriptComment.ReplaceAll(data, []byte(" "))
	if bytes.ContainsAny(data, "\x00\"*;={") {
		return nil
	}
	// What each command that is open ends with.
	var result, ends []string
	tokens := scriptToken.FindAllString(string(data), -1)
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if i+1 < len(tokens) && tokens[i+1] == "(" {
			i++
			switch {
			case token == "INPUT" && len(ends) == 0:
				ends = append(ends, "")
			case token == "GROUP" && len(ends) == 0:
				result, ends = append(result, "--start-group"), append(ends, "--end-group")
			case token == "AS_NEEDED" && len(ends) == 1:
				result, ends = append(result, "--push-state", "--as-needed"), append(ends, "--pop-state")
			default:
				return nil
			}
			continue
		}
		if len(ends) == 0 || token == "(" {
			return nil
		}
		if token == ")" {
			if end := ends[len(ends)-1]; end != "" {
				result = append(result, end)
			}
			ends = ends[:len(ends)-1]
			continue
		}
		input := l.scriptInput(token, filepath.Dir(path), cwd)
		if input == "" {
			return nil
		}
		result = append(result, input)
	}
	if len(ends) > 0 {
		return nil
	}
	return result
}

// scriptInput returns the argument for an input of a script in the given directory, or nothing if
// it doesn't exist.
func (l *invocation) scriptInput(name, directory, cwd string) string {
	if strings.HasPrefix(name, "-l") {
		// The linker may look for it in directories of its own.
		return name
	}
	if info, err := os.Stat(absolute(cwd, name)); err == nil && info.Mode().IsRegular() {
		return name
	}
	switch {
	case filepath.IsAbs(name):
		return ""
	case findLibrary(":"+name, []string{directory}, false, cwd) != "":
		return filepath.Join(directory, name)
	case findLibrary(":"+name, l.directories, false, cwd) != "":
		return "-l:" + name
	}
	return ""
}

func findLibrary(name string, directories []string, static bool, cwd string) string {
	names := []string{"lib" + name + ".so", "lib" + name + ".a"}
	if static {
		names = names[1:]
	}
	if exact, ok := strings.CutPrefix(name, ":"); ok {
		names = []string{exact}
	}
	for _, d := range directories {
		for _, n := range names {
			path := absolute(cwd, filepath.Join(d, n))
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return path
			}
		}
	}
	return ""
}

// temporaryObject matches what the compiler driver creates if a command both
// compiles and links.
var temporaryObject = regexp.MustCompile(`^cc[A-Za-z0-9]{6}\.o$`)

func (s *standIn) link(args []string) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	l := s.parseLink(args, cwd)
	args = l.args
	missing := slices.DeleteFunc(slices.Clone(l.missing), func(name string) bool { return !s.isMissing(name) })
	if l.output < 0 || len(missing) > 0 || !s.isSource(absolute(cwd, args[l.output])) {
		return s.runActual(args)
	}
	driver, err := s.driverPath()
	if err != nil {
		return err
	}
	// The linker compiles with these, for link-time optimization.
	variables := append(environment(os.Environ()), "COLLECT_GCC="+s.driver, "COLLECT_GCC_OPTIONS="+os.Getenv("COLLECT_GCC_OPTIONS"))
	r := &units.Recipe{Driver: driver, Args: slices.Clone(args), Output: l.output, Directory: cwd, Environment: variables, Inputs: map[int]*units.Input{}}
	replaces, err := s.describeInputs(r, l)
	if err != nil {
		// The actual one has a message for this.
		return errors.Join(appendLines(s.state("log"), err.Error()), s.runActual(args))
	}
	if !replaces {
		return s.runActual(args)
	}
	r.Args[l.output], r.Searched, r.Partial, r.Map = "", l.missing, l.partial, l.mapped
	if l.mapped > 0 {
		r.Args[l.mapped] = l.mapPrefix
	}
	if r.Linker, err = s.programPath(); err != nil {
		return err
	}
	if err := s.addOwnPrograms(r, nil); err != nil {
		return err
	}
	others, err := s.addPlugins(r, l.others)
	if err != nil {
		return err
	}
	if r.Files, err = s.storeOthers(others); err != nil {
		return err
	}
	if l.partial {
		return s.linkPartially(r, l, cwd)
	}
	template, err := s.template(l)
	if err != nil {
		return err
	}
	if r.Runpath, err = units.RunpathOf(template); err != nil {
		return err
	}
	content, err := s.store(r)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(content, units.Marker)
	if err := s.placeMap(l, name, cwd); err != nil {
		return err
	}
	output := absolute(cwd, args[l.output])
	// A link to another file, or that is in use.
	if err := removeFile(output); err != nil {
		return err
	}
	if isTest(output) {
		if err := s.tryLink(name); err != nil {
			return err
		}
	}
	return os.WriteFile(output, fillTemplate(template, name), 0o777)
}

// describeInputs adds what files consist of to a recipe. It returns whether to write a
// placeholder, rather than running the actual linker.
func (s *standIn) describeInputs(r *units.Recipe, l *invocation) (bool, error) {
	compiled, selected, hasOthers := false, false, false
	for i, path := range l.files {
		if !s.isBuilt(path) {
			r.Inputs[i] = &units.Input{Path: path}
			hasOthers = true
			continue
		}
		described, err := s.describe(path)
		if err != nil {
			return false, err
		}
		r.Inputs[i] = described
		compiled = compiled || len(described.Recipes) > 0 || described.Archive
		hasOthers = hasOthers || described.HasContents()
		selected = selected || l.selects[i] && len(described.AllRecipes()) > 0 && described.Archive
	}
	if !compiled {
		// Part of a test, or written in another language.
		return false, nil
	}
	// Merging placeholders has the output refer to the recipes of all of them. It wouldn't
	// refer to actual objects.
	return !l.partial || selected || hasOthers || l.mapped > 0, nil
}

// linkPartially writes the placeholder for an object that consists of others.
func (s *standIn) linkPartially(r *units.Recipe, l *invocation, cwd string) error {
	content, err := s.store(r)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(content, units.Marker)
	if err := s.placeMap(l, name, cwd); err != nil {
		return err
	}
	return s.placeObject(machine(r), name, absolute(cwd, l.args[l.output]))
}

// placeMap has the path that the linker would describe its output at refer to a file that
// gets its contents once something reads it, see createLibrary. That rarely happens, and
// takes compiling everything.
func (s *standIn) placeMap(l *invocation, name, cwd string) error {
	if l.mapped == 0 {
		return nil
	}
	recipe, err := s.store(&units.Recipe{Part: units.PartMap, Inputs: map[int]*units.Input{0: {Recipes: []string{name}}}})
	if err != nil {
		return err
	}
	created := s.state("libraries", strings.TrimPrefix(recipe, units.Marker))
	// It exists before that, and is as recent as the output.
	f, err := os.OpenFile(created, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	now := time.Now()
	path := absolute(cwd, strings.TrimPrefix(l.args[l.mapped], l.mapPrefix))
	return errors.Join(f.Close(), os.Chtimes(created, now, now), removeFile(path), os.Symlink(created, path))
}

// removeFile does so if it exists.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// tryLink links for a check of whether something is in a library that the project builds
// itself, like those that MPFR does for GMP as part of GCC. A placeholder of the library
// has no symbols. What the check compiled itself is an actual object already.
func (s *standIn) tryLink(name string) error {
	// Programs of recipes get run directly, rather than being in the place of others.
	plain := newStandIn(s.directory)
	if err := plain.compileFor(name); err != nil {
		return err
	}
	_, err := plain.create(name)
	return err
}

// addPlugins adds libraries of the project that the linker loads, like the plugin of GCC does
// for its own libraries. What is there is a placeholder. It returns the paths of others.
func (s *standIn) addPlugins(r *units.Recipe, paths []string) (others []string, err error) {
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || !s.isBuilt(path) {
			continue
		}
		described, err := s.describe(path)
		if err != nil {
			return nil, err
		}
		if len(described.Recipes) == 0 {
			others = append(others, path)
			continue
		}
		if r.Programs == nil {
			r.Programs = map[string]*units.Input{}
		}
		r.Programs[path] = described
	}
	return others, nil
}

// storeOthers stores the contents of files of the project, such as version scripts.
func (s *standIn) storeOthers(paths []string) (map[string]string, error) {
	var result map[string]string
	for _, path := range paths {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || !s.isBuilt(path) {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if result == nil {
			result = map[string]string{}
		}
		result[path] = units.Digest(data)
		if err := s.storeContents(result[path], data); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// isMissing is whether the linker doesn't find a library either. It looks in more
// directories than those that options specify.
func (s *standIn) isMissing(name string) bool {
	linker, err := s.actual("ld")
	if err != nil {
		return true
	}
	output, err := s.cached("library "+name+" for "+linker, func() ([]byte, error) {
		// This fails, but not because of the library if that exists.
		data, _ := runTool(s.directory, environment(os.Environ()), linker, "-o", "/dev/null", "-l"+name)
		return fmt.Append(nil, strings.Contains(string(data), "-l"+name)), nil
	})
	return err != nil || string(output) == "true"
}

// describe returns what a file consists of.
func (s *standIn) describe(path string) (*units.Input, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return units.Describe(path, data, s.storeContents)
}

func (s *standIn) storeContents(digest string, data []byte) error {
	stored := s.state("contents", digest)
	if _, err := os.Stat(stored); err == nil {
		return nil
	}
	return writeAtomically(stored, data, 0o644)
}
