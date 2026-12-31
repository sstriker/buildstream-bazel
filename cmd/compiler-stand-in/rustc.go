package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
)

// rustcWrapper is the name to run this by in place of rustc. Cargo does so if the variable
// RUSTC_WRAPPER has the path of a link with that name.
const rustcWrapper = "rustc-wrapper"

// crate is an invocation of rustc by Cargo.
type crate struct {
	args  []string
	name  string
	types []string
	emit  map[string]bool
	// output is the index of the directory for outputs, or -1.
	output int
	source string
	// externs has the paths of other crates, by index. Those may follow a name.
	externs map[int]string
	// native and libraries are where to look for libraries and their names, and dependencies
	// has the indexes of directories with crates.
	native, libraries []string
	dependencies      []int
	// metadata is whether Cargo runs this, rather than a build script that checks something.
	metadata   bool
	suffix     string
	linker     string
	linkerArgs []string
	// notifies is whether to tell about each output, and prints whether to print what the
	// outcome of compiling it tells.
	notifies, prints bool
}

// rustcOptions are those that another argument follows.
var rustcOptions = map[string]bool{
	"--allow": true, "--cap-lints": true, "--cfg": true, "--check-cfg": true, "--codegen": true, "--color": true, "--crate-name": true, "--crate-type": true,
	"--deny": true, "--diagnostic-width": true, "--edition": true, "--emit": true, "--error-format": true, "--explain": true, "--extern": true, "--forbid": true,
	"--force-warn": true, "--json": true, "--out-dir": true, "--print": true, "--remap-path-prefix": true, "--sysroot": true, "--target": true, "--warn": true,
	"-A": true, "-C": true, "-D": true, "-F": true, "-L": true, "-W": true, "-Z": true, "-l": true, "-o": true,
}

func parseCrate(args []string) *crate {
	c := &crate{args: args, emit: map[string]bool{}, output: -1, externs: map[int]string{}, linker: "cc"}
	for i := 0; i < len(args); i++ {
		name, value, joined := args[i], "", false
		if strings.HasPrefix(name, "--") {
			name, value, joined = strings.Cut(name, "=")
		} else if len(name) > 2 && name[0] == '-' {
			name, value, joined = name[:2], name[2:], true
		}
		if !joined && rustcOptions[name] && i+1 < len(args) {
			i++
			value = args[i]
		}
		switch name {
		case "--crate-name":
			c.name = value
		case "--crate-type":
			c.types = append(c.types, strings.Split(value, ",")...)
		case "--emit":
			for kind := range strings.SplitSeq(value, ",") {
				c.emit[kind] = true
			}
		case "--out-dir":
			c.output = i
			if joined {
				// It has to be an argument of its own.
				c.output = -1
			}
		case "--extern":
			if _, path, ok := strings.Cut(value, "="); ok {
				c.externs[i] = path
			}
		case "--json":
			c.notifies = slices.Contains(strings.Split(value, ","), "artifacts")
		case "--print":
			c.prints = true
		case "-L":
			kind, directory, ok := strings.Cut(value, "=")
			switch {
			case ok && kind == "dependency":
				c.dependencies = append(c.dependencies, i)
			case ok && (kind == "native" || kind == "all"):
				c.native = append(c.native, directory)
			case !ok:
				c.native = append(c.native, value)
			}
		case "-l":
			c.libraries = append(c.libraries, value)
		case "-C", "--codegen":
			c.addCodegen(value)
		default:
			if !strings.HasPrefix(name, "-") {
				c.source = name
			}
		}
	}
	return c
}

func (c *crate) addCodegen(option string) {
	name, value, _ := strings.Cut(option, "=")
	switch name {
	case "metadata":
		c.metadata = true
	case "extra-filename":
		c.suffix = value
	case "linker":
		c.linker = value
	case "link-arg":
		c.linkerArgs = append(c.linkerArgs, value)
	case "link-args":
		c.linkerArgs = append(c.linkerArgs, strings.Fields(value)...)
	}
}

// isScript is whether this is a build script, which Cargo then runs.
func (c *crate) isScript() bool {
	return strings.HasPrefix(c.name, "build_script_") && slices.Contains(c.types, "bin")
}

// outputs returns the names of what this writes, with what kind of output each is.
func (c *crate) outputs() map[string]string {
	result := map[string]string{}
	base := c.name + c.suffix
	for _, kind := range c.types {
		switch kind {
		case "bin":
			result[base] = kind
		case "lib", "rlib":
			result["lib"+base+".rlib"] = "lib"
		case "staticlib":
			result["lib"+base+".a"] = kind
		case "cdylib", "dylib", "proc-macro":
			result["lib"+base+".so"] = kind
		}
	}
	if !c.emit["link"] {
		clear(result)
	}
	if c.emit["metadata"] {
		result["lib"+base+".rmeta"] = "lib"
	}
	return result
}

// isReplaceable is whether all that it writes can be placeholders.
func (c *crate) isReplaceable() bool {
	for kind := range c.emit {
		if kind != "dep-info" && kind != "metadata" && kind != "link" {
			return false
		}
	}
	return c.name != "" && c.metadata && c.output >= 0 && len(c.outputs()) > 0
}

// rustc takes the place of that, given its path and the arguments for it.
func (s *standIn) rustc(args []string) error {
	if len(args) == 0 {
		return errors.New("the first argument has to be the path of rustc")
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	c := parseCrate(expandLines(args[1:]))
	source := absolute(cwd, c.source)
	if !c.isReplaceable() || !s.isSource(source) {
		return syscall.Exec(path, args, os.Environ())
	}
	s.driver = c.linker
	r, err := s.crateRecipe(c, path, cwd, source)
	if err != nil {
		return err
	}
	content, err := s.store(r)
	if err != nil {
		return err
	}
	id := strings.TrimPrefix(content, units.Marker)
	directory := absolute(cwd, c.args[c.output])
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	if c.isScript() || c.prints {
		if err := s.buildCrate(id, directory); err != nil {
			_ = appendLines(s.state("log"), err.Error())
			return err
		}
	} else if err := s.replaceCrate(c, r, id, directory); err != nil {
		return err
	}
	return c.notify(directory)
}

// expandLines replaces arguments that refer to a file. Unlike for GCC, each line is one.
func expandLines(args []string) []string {
	var result []string
	for _, a := range args {
		if name, ok := strings.CutPrefix(a, "@"); ok {
			if data, err := os.ReadFile(name); err == nil {
				result = append(result, strings.Split(trimNewline(string(data)), "\n")...)
				continue
			}
		}
		result = append(result, a)
	}
	return result
}

// notify does what Cargo waits for: it writes what the crate depends on, which only matters
// for running Cargo again, and tells about the outputs.
func (c *crate) notify(directory string) error {
	outputs := c.outputs()
	names := slices.Sorted(maps.Keys(outputs))
	if c.emit["dep-info"] {
		file := filepath.Join(directory, c.name+c.suffix+".d")
		if err := os.WriteFile(file, fmt.Appendf(nil, "%s: %s\n\n%[2]s:\n", filepath.Join(directory, names[0]), c.source), 0o644); err != nil {
			return err
		}
	}
	if !c.notifies {
		return nil
	}
	for _, name := range names {
		kind := "link"
		if strings.HasSuffix(name, ".rmeta") {
			kind = "metadata"
		}
		fmt.Fprintf(os.Stderr, "{\"$message_type\":\"artifact\",\"artifact\":%q,\"emit\":%q}\n", filepath.Join(directory, name), kind)
	}
	return nil
}

// replaceCrate writes placeholders. Only this program reads the ones of libraries.
func (s *standIn) replaceCrate(c *crate, r *units.Recipe, id, directory string) error {
	for name, kind := range c.outputs() {
		path := filepath.Join(directory, name)
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		if kind == "lib" || kind == "proc-macro" {
			if err := os.WriteFile(path, []byte(units.Marker+id+"\n"), 0o644); err != nil {
				return err
			}
			continue
		}
		part, err := s.store(&units.Recipe{
			Driver: r.Driver, Args: []string{}, Directory: r.Directory, Environment: slices.Clone(r.Environment), Part: name,
			Inputs: map[int]*units.Input{0: {Path: path, Recipes: []string{id}}},
		})
		if err != nil {
			return err
		}
		data, err := s.partTemplate(kind, c.linkerArgs, strings.TrimPrefix(part, units.Marker))
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, data, 0o777); err != nil {
			return err
		}
	}
	return nil
}

// partTemplate returns the placeholder for a file that programs other than rustc use.
func (s *standIn) partTemplate(kind string, linkerArgs []string, id string) ([]byte, error) {
	if kind != "staticlib" {
		var args []string
		for _, a := range linkerArgs {
			if passed, ok := strings.CutPrefix(a, "-Wl,"); ok {
				args = append(args, strings.Split(passed, ",")...)
			}
		}
		l := parseInvocation(args, "/")
		l.shared = kind != "bin"
		data, err := s.template(l)
		return fillTemplate(data, id), err
	}
	directory, err := os.MkdirTemp(s.state(), "part-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	object, err := s.markerObject(&units.Recipe{}, id, directory)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(object, filepath.Join(directory, units.PartMember)); err != nil {
		return nil, err
	}
	archiver, err := s.actual("ar")
	if err != nil {
		return nil, err
	}
	if messages, err := runTool(directory, nil, archiver, "qcsD", "part.a", units.PartMember); err != nil {
		return nil, fmt.Errorf("%w: %s", err, messages)
	}
	return os.ReadFile(filepath.Join(directory, "part.a"))
}

// crateRecipe returns the one for a crate, with all files that it may use.
func (s *standIn) crateRecipe(c *crate, rustc, cwd, source string) (*units.Recipe, error) {
	driver, err := s.driverPath()
	if err != nil {
		return nil, err
	}
	r := &units.Recipe{
		Driver: driver, Args: slices.Clone(c.args), Output: c.output, Directory: cwd, Environment: environment(os.Environ()), Source: source,
		Inputs: map[int]*units.Input{},
		Crate:  &units.Crate{Name: c.name, Rustc: rustc, Outputs: slices.Sorted(maps.Keys(c.outputs()))},
	}
	add := func(i *units.Input) { r.Inputs[len(r.Inputs)] = i }
	for _, index := range slices.Sorted(maps.Keys(c.externs)) {
		path := absolute(cwd, c.externs[index])
		id, err := recipeOf(path)
		if err != nil {
			// Such as one that comes with the compiler.
			add(&units.Input{Path: path})
			continue
		}
		add(&units.Input{Path: path, Recipes: []string{id}})
	}
	files, libraries, err := s.packageFiles(source)
	if err != nil {
		return nil, err
	}
	if r.Headers, err = s.storeList(files); err != nil {
		return nil, err
	}
	for _, path := range s.nativeLibraries(c, cwd, libraries) {
		if !s.isBuilt(path) {
			add(&units.Input{Path: path})
			continue
		}
		input, err := s.describe(path)
		if err != nil {
			return nil, err
		}
		add(input)
	}
	r.Files, err = s.storeOthers(linkerFiles(c.linkerArgs, cwd))
	return r, err
}

// linkerFiles returns the paths that arguments for the linker can have.
func linkerFiles(args []string, cwd string) []string {
	var result []string
	for _, a := range args {
		for _, part := range strings.FieldsFunc(a, func(c rune) bool { return c == ',' || c == '=' }) {
			if !strings.HasPrefix(part, "-") {
				result = append(result, absolute(cwd, part))
			}
		}
	}
	return result
}

// nativeLibraries returns the paths of libraries that a crate or its options have the names of.
func (s *standIn) nativeLibraries(c *crate, cwd string, names []string) []string {
	result := map[string]bool{}
	look := func(name string, static bool) {
		path := findLibrary(name, c.native, static, cwd)
		if path == "" {
			path = s.systemLibrary(name)
		}
		if path != "" {
			result[path] = true
		}
	}
	for _, option := range c.libraries {
		// Such as static:+whole-archive=name:rename.
		kind, name, ok := strings.Cut(option, "=")
		if !ok {
			kind, name = "", option
		}
		name, _, _ = strings.Cut(name, ":")
		look(name, strings.HasPrefix(kind, "static"))
	}
	for _, a := range c.linkerArgs {
		if name, ok := strings.CutPrefix(a, "-l"); ok {
			look(name, false)
		} else if path := absolute(cwd, a); compiledFile.MatchString(a) && isRegular(path) {
			result[path] = true
		}
	}
	for _, name := range names {
		look(name, false)
	}
	return slices.Sorted(maps.Keys(result))
}

var compiledFile = regexp.MustCompile(`^[^-].*\.(?:o|a|so)$`)

func isRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// systemLibrary returns the path of a library where the compiler driver looks for these.
func (s *standIn) systemLibrary(name string) string {
	driver, err := s.driverPath()
	if err != nil {
		return ""
	}
	for _, file := range []string{"lib" + name + ".so", "lib" + name + ".a"} {
		output, err := s.cached("file "+file+" of "+driver, func() ([]byte, error) {
			command := exec.Command(driver, "-print-file-name="+file)
			command.Env = environment(os.Environ())
			return command.Output()
		})
		if path := trimNewline(string(output)); err == nil && filepath.IsAbs(path) {
			return filepath.Clean(path)
		}
	}
	return ""
}

var (
	// includesFile matches how code refers to other files, of which modules have the names that
	// one expects otherwise. Package narrow leaves these, and what matches linkedLibrary.
	includesFile  = regexp.MustCompile(`\binclude(?:_str|_bytes)?!\s*\(\s*"([^"\n]+)"|#!?\[[^\]\n]*\bpath\s*=\s*"([^"\n]+)"`)
	linkedLibrary = regexp.MustCompile(`#\[link\([^\]]*?\bname\s*=\s*"([^"]+)"`)
)

// packageFiles returns all files of the package that a crate belongs to, what its build script
// wrote, and others that the code or variables refer to. That's more than what it uses, but
// one would have to compile it to tell. It also returns the names of libraries.
func (s *standIn) packageFiles(source string) (paths, libraries []string, err error) {
	found := map[string]bool{source: true}
	directory := os.Getenv("CARGO_MANIFEST_DIR")
	if directory == "" {
		directory = filepath.Dir(source)
	}
	if err := addPackage(directory, found); err != nil {
		return nil, nil, err
	}
	if output := os.Getenv("OUT_DIR"); output != "" {
		if err := addPackage(output, found); err != nil {
			return nil, nil, err
		}
	}
	for _, v := range os.Environ() {
		if _, value, _ := strings.Cut(v, "="); s.isBuilt(value) && isRegular(value) {
			found[value] = true
		}
	}
	names := map[string]bool{}
	queue := slices.Sorted(maps.Keys(found))
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if filepath.Ext(path) != ".rs" {
			continue
		}
		code, err := s.readCode(path)
		if err != nil {
			return nil, nil, err
		}
		for _, match := range linkedLibrary.FindAllSubmatch(code, -1) {
			names[string(match[1])] = true
		}
		for _, match := range includesFile.FindAllSubmatch(code, -1) {
			other := absolute(filepath.Dir(path), string(match[1])+string(match[2]))
			if !found[other] && s.isBuilt(other) && isRegular(other) {
				found[other] = true
				queue = append(queue, other)
			}
		}
	}
	return slices.Sorted(maps.Keys(found)), slices.Sorted(maps.Keys(names)), nil
}

// separate are directories of packages that have crates of their own, or none.
var separate = map[string]bool{".git": true, "benches": true, "examples": true, "target": true, "tests": true}

func addPackage(directory string, found map[string]bool) error {
	return filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == directory {
				return nil
			}
			name := entry.Name()
			if separate[name] && filepath.Dir(path) == directory || isRegular(filepath.Join(path, "Cargo.toml")) {
				return filepath.SkipDir
			}
			return nil
		}
		// What build scripts compile is an input if anything links it.
		if isRegular(path) && !compiledFile.MatchString(path) {
			found[path] = true
		}
		return nil
	})
}

// needCrate asks for all files of a crate that lack their contents.
func (s *standIn) needCrate(r *units.Recipe) error {
	data, err := os.ReadFile(s.state("headers", r.Headers))
	if err != nil {
		return err
	}
	var failures []error
	for name := range strings.SplitSeq(string(data), "\n") {
		if err := s.needSource(name); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// buildCrate compiles a crate and all that it depends on, and copies the outputs.
func (s *standIn) buildCrate(id, directory string) error {
	if err := s.compileFor(id); err != nil {
		return err
	}
	created, err := s.create(id)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(created)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := copyProgram(filepath.Join(created, entry.Name()), filepath.Join(directory, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}

// crates returns the digests of the recipes of all crates that one uses, including itself.
func (s *standIn) crates(id string, result map[string]bool) error {
	if result[id] {
		return nil
	}
	r, err := s.load(id)
	if err != nil {
		return err
	}
	if r.Crate != nil {
		result[id] = true
	}
	if r.Crate == nil && r.Part == "" {
		return nil
	}
	for _, i := range r.Inputs {
		for _, other := range i.Recipes {
			if err := s.crates(other, result); err != nil {
				return err
			}
		}
	}
	return nil
}

// compileCrate has the outputs in a directory, given another one for temporary files.
func (s *standIn) compileCrate(r *units.Recipe, directory, output string) error {
	dependencies, native := filepath.Join(directory, "dependencies"), filepath.Join(directory, "native")
	if err := errors.Join(os.RemoveAll(output), os.RemoveAll(dependencies), os.MkdirAll(output, 0o755), os.MkdirAll(dependencies, 0o755), os.MkdirAll(native, 0o755)); err != nil {
		return err
	}
	used := map[string]bool{}
	for _, i := range slices.Sorted(maps.Keys(r.Inputs)) {
		input := r.Inputs[i]
		for _, id := range input.Recipes {
			if err := s.crates(id, used); err != nil {
				return err
			}
		}
		if !input.Archive {
			continue
		}
		archive, err := s.createArchive(input, filepath.Join(directory, fmt.Sprintf("input-%d", i)))
		if err != nil {
			return err
		}
		if err := copyProgram(archive, filepath.Join(native, filepath.Base(input.Path))); err != nil {
			return err
		}
	}
	for id := range used {
		created, err := s.create(id)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(created)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := os.Symlink(filepath.Join(created, entry.Name()), filepath.Join(dependencies, entry.Name())); err != nil && !os.IsExist(err) {
				return err
			}
		}
	}
	c := parseCrate(r.Args)
	args := []string{"-L", "native=" + native}
	args = append(args, r.Args...)
	args[r.Output+2] = output
	for i, path := range c.externs {
		if actual := filepath.Join(dependencies, filepath.Base(path)); isRegular(actual) {
			args[i+2] = strings.Replace(args[i+2], path, actual, 1)
		}
	}
	for _, i := range c.dependencies {
		args[i+2] = "dependency=" + dependencies
	}
	messages, err := runTool(r.Directory, r.Environment, append([]string{r.Crate.Rustc}, args...)...)
	if err != nil {
		return fmt.Errorf("compiling %s: %w\n%s", r.Source, err, messages)
	}
	if c.prints {
		// Such as the libraries that a static one needs.
		_, err = os.Stderr.Write(messages)
	}
	return err
}
