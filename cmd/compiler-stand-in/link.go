package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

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
	// maps are files that the linker describes the output in.
	maps []string
	// missing has the libraries that don't exist.
	missing []string
	// search has the options for where the output looks for libraries.
	search []string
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
	l := &invocation{args: args, output: -1, files: map[int]string{}}
	var directories []string
	static := false
	library := func(i int, name string) {
		if path := findLibrary(name, directories, static, cwd); path != "" {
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
			directories = append(directories, directory)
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
			l.maps = append(l.maps, value)
		case "-l", "-library":
			library(i, value)
		default:
			if name, ok := strings.CutPrefix(original, "-l"); ok {
				library(i, name)
			} else if !strings.HasPrefix(original, "-") {
				l.files[i] = absolute(cwd, original)
			}
		}
	}
	return l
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
	l := parseInvocation(args, cwd)
	missing := slices.DeleteFunc(slices.Clone(l.missing), func(name string) bool { return !s.isMissing(name) })
	if l.output < 0 || l.partial || len(missing) > 0 || !s.isSource(absolute(cwd, args[l.output])) {
		return s.runActual(args)
	}
	driver, err := s.driverPath()
	if err != nil {
		return err
	}
	// The linker compiles with these, for link-time optimization.
	variables := append(environment(os.Environ()), "COLLECT_GCC="+s.driver, "COLLECT_GCC_OPTIONS="+os.Getenv("COLLECT_GCC_OPTIONS"))
	r := &units.Recipe{Driver: driver, Args: slices.Clone(args), Output: l.output, Directory: cwd, Environment: variables, Inputs: map[int]*units.Input{}}
	compiled := false
	for i, path := range l.files {
		if !s.isBuilt(path) {
			r.Inputs[i] = &units.Input{Path: path}
			continue
		}
		if r.Inputs[i], err = s.describe(path); err != nil {
			// The actual one has a message for this.
			return errors.Join(appendLines(s.state("log"), err.Error()), s.runActual(args))
		}
		compiled = compiled || len(r.Inputs[i].Recipes) > 0 || r.Inputs[i].Archive
	}
	if !compiled {
		// Part of a test, or written in another language.
		return s.runActual(args)
	}
	r.Args[l.output], r.Searched = "", l.missing
	if r.Files, err = s.storeOthers(l.others); err != nil {
		return err
	}
	if r.Linker, err = s.programPath(); err != nil {
		return err
	}
	if err := s.addOwnPrograms(r, nil); err != nil {
		return err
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
	for _, path := range l.maps {
		if err := os.WriteFile(absolute(cwd, path), nil, 0o644); err != nil {
			return err
		}
	}
	output := absolute(cwd, args[l.output])
	// A link to another file, or that is in use.
	if err := os.Remove(output); err != nil && !os.IsNotExist(err) {
		return err
	}
	name := strings.TrimPrefix(content, units.Marker)
	if isTest(output) {
		if err := s.tryLink(name); err != nil {
			return err
		}
	}
	return os.WriteFile(output, fillTemplate(template, name), 0o777)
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
