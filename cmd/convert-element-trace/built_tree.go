package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// builtTree converts a trace with the tree that the build ran in at hand, in
// the state in which the build left it (--built-tree). In contrast to the
// other mode, which only has the trace, this yields rules that compile in a
// sandbox: with headers, include directories, and flags that differ between
// the files of a library. Generated files are part of the tree as well, so the
// rules refer to them like to any other source.
//
// Knowing what a build left behind also tells programs of the project apart
// from those that a configure script compiles to test the system, as these are
// gone by then.
//
// Anything that can't be converted faithfully is an error, as opposed to being
// left out.
type builtTree struct {
	// root is the absolute path of the tree, at the time of the build.
	root string
	// installRoot is the directory that the build installed to, if known.
	installRoot string
	// packagePath is where compilers find the tree, relative to their
	// working directory. It prefixes -I flags.
	packagePath string
	imports     *manifest.Resolver
}

// command is an invocation of a compiler driver or archiver. All paths are
// absolute.
type command struct {
	out        string
	srcs       []string
	objs       []string
	libFiles   []string // libraries that are passed as files
	libNames   []string // -l
	includes   []string // -I and the like, as pairs of the flag and directory
	copts      []string // in the original order
	defines    []string
	compile    bool
	shared     bool
	archive    bool
	forcedHdrs []string // -include
}

// unit is a source file, together with the way in which it is compiled.
type unit struct {
	src     string
	copts   []string
	defines []string
}

// module is a library or program that consists of object files.
type module struct {
	name    string
	link    *command
	units   []unit
	deps    []string
	options []string
}

// flagsWithArgument are options of GCC and Clang whose argument may be passed
// separately. The ones that are of interest are dealt with individually.
var flagsWithArgument = map[string]bool{
	"-MF": true, "-MT": true, "-MQ": true, "-MJ": true, "-Xlinker": true,
	"-Xassembler": true, "-Xpreprocessor": true, "-T": true, "-u": true,
	"-z": true, "-aux-info": true, "-dumpbase": true, "-dumpdir": true,
}

// systemLibraries are part of the toolchain.
var systemLibraries = map[string]bool{
	"atomic": true, "dl": true, "m": true, "pthread": true, "resolv": true,
	"rt": true, "stdc++": true, "util": true,
	// Every link has these.
	"c": false, "gcc": false, "gcc_s": false,
}

func isCompilerDriver(bin string) bool {
	// Versions, as in gcc-13.
	if i := strings.LastIndexByte(bin, '-'); i >= 0 && strings.Trim(bin[i+1:], "0123456789.") == "" {
		bin = bin[:i]
	}
	// Targets, as in x86_64-unknown-linux-gnu-gcc.
	bin = bin[strings.LastIndexByte(bin, '-')+1:]
	switch bin {
	case "cc", "gcc", "g++", "clang", "clang++", "c++", "cxx", "c99", "c11":
		return true
	}
	return false
}

func isArchiver(bin string) bool {
	return bin == "ar" || strings.HasSuffix(bin, "-ar")
}

func isAnyObjectFile(p string) bool {
	switch filepath.Ext(p) {
	case ".o", ".lo", ".os":
		return true
	}
	return false
}

func isLibraryFile(p string) bool {
	return strings.HasSuffix(p, ".a") || libraryName(p) != ""
}

// libraryName returns "foo" for libfoo.a, libfoo.so and libfoo.so.1.2-bar.
func libraryName(p string) string {
	base := filepath.Base(p)
	if name, ok := strings.CutSuffix(base, ".a"); ok {
		return strings.TrimPrefix(name, "lib")
	}
	if name, version, ok := strings.Cut(base, ".so"); ok && (version == "" || version[0] == '.') {
		return strings.TrimPrefix(name, "lib")
	}
	return ""
}

func absolute(cwd, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

// parseCommand returns ok=false for anything that isn't of interest.
func parseCommand(cwd string, argv []string) (*command, bool) {
	if len(argv) == 0 {
		return nil, false
	}
	bin := filepath.Base(argv[0])
	if isArchiver(bin) {
		ev, ok := classifyArchiver(argv)
		if !ok {
			return nil, false
		}
		c := &command{out: absolute(cwd, ev.Out), archive: true}
		for _, a := range argv[3:] {
			if isAnyObjectFile(a) {
				c.objs = append(c.objs, absolute(cwd, a))
			}
		}
		return c, true
	}
	if !isCompilerDriver(bin) {
		return nil, false
	}

	p := &driverParser{cwd: cwd, argv: argv[1:]}
	for len(p.argv) > 0 {
		a := p.argv[0]
		p.argv = p.argv[1:]
		switch a {
		case "-E", "-S", "-M", "-MM":
			return nil, false
		}
		if !p.modeOrIgnored(a) && !p.withArgument(a) {
			p.other(a)
		}
	}
	c := &p.command
	if c.compile && c.out == "" && len(c.srcs) == 1 {
		base := filepath.Base(c.srcs[0])
		c.out = filepath.Join(cwd, strings.TrimSuffix(base, filepath.Ext(base))+".o")
	}
	return c, c.out != "" && len(c.srcs)+len(c.objs) > 0
}

// driverParser processes the arguments of a compiler driver.
type driverParser struct {
	command

	cwd string
	// argv has the remaining arguments.
	argv []string
}

func (p *driverParser) modeOrIgnored(a string) bool {
	switch {
	case a == "-c":
		p.compile = true
	case a == "-shared":
		p.shared = true
	case flagsWithArgument[a]:
		p.next()
	case strings.HasPrefix(a, "-M"):
		// Writes dependencies to a file.
	default:
		return false
	}
	return true
}

// next consumes the argument of a flag.
func (p *driverParser) next() string {
	if len(p.argv) == 0 {
		return ""
	}
	value := p.argv[0]
	p.argv = p.argv[1:]
	return value
}

// withArgument handles flags whose argument is either part of them, or the
// next one.
func (p *driverParser) withArgument(a string) bool {
	// Those that start with another one come first.
	for _, flag := range []string{"-include", "-isystem", "-iquote", "-idirafter", "-I", "-o", "-D", "-l", "-L"} {
		value, ok := strings.CutPrefix(a, flag)
		if !ok {
			continue
		}
		if value == "" {
			value = p.next()
		}
		switch flag {
		case "-include":
			p.forcedHdrs = append(p.forcedHdrs, absolute(p.cwd, value))
		case "-o":
			p.out = absolute(p.cwd, value)
		case "-D":
			// Part of what Bazel considers a compilation mode.
			if value != "NDEBUG" {
				p.defines = append(p.defines, value)
			}
		case "-l":
			p.libNames = append(p.libNames, value)
		case "-L":
			// The rules of a library tell where it is.
		default:
			p.includes = append(p.includes, flag, absolute(p.cwd, value))
		}
		return true
	}
	return false
}

func (p *driverParser) other(a string) {
	switch {
	case strings.HasPrefix(a, "-Wl,"):
		// Mostly properties of shared libraries, which are up to
		// Bazel.
	case strings.HasPrefix(a, "-"):
		p.copts = append(p.copts, a)
	case isSourceFile(a):
		p.srcs = append(p.srcs, absolute(p.cwd, a))
	case isAnyObjectFile(a):
		p.objs = append(p.objs, absolute(p.cwd, a))
	case isLibraryFile(a):
		p.libFiles = append(p.libFiles, absolute(p.cwd, a))
	}
}

// copiedObject recognizes commands that make an object file available under
// another name.
func copiedObject(cwd string, argv []string) (from, to string, ok bool) {
	switch filepath.Base(argv[0]) {
	case "cp", "ln", "mv":
	default:
		return "", "", false
	}
	var paths []string
	for _, a := range argv[1:] {
		if !strings.HasPrefix(a, "-") {
			paths = append(paths, absolute(cwd, a))
		}
	}
	if len(paths) != 2 || !isAnyObjectFile(paths[0]) {
		return "", "", false
	}
	if !isAnyObjectFile(paths[1]) {
		paths[1] = filepath.Join(paths[1], filepath.Base(paths[0]))
	}
	return paths[0], paths[1], true
}

// relative returns the path of a file relative to the tree, or ok=false if it
// is outside of it.
func (t *builtTree) relative(p string) (string, bool) {
	rel, err := filepath.Rel(t.root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// convert returns the targets for everything that the build left behind.
func (t *builtTree) convert(trace []byte) (*ir.Package, error) {
	compiles := map[string]*command{}
	var links []*command
	var reads []string
	for _, line := range strings.Split(string(trace), "\n") {
		if rest, ok := strings.CutPrefix(line, `openat(AT_FDCWD, "`); ok {
			if p, _, ok := strings.Cut(rest, `"`); ok {
				reads = append(reads, p)
			}
			continue
		}
		argv, ok := parseExecveLine(line)
		if !ok {
			continue
		}
		cwd := parseCwdAnnotation(line)
		if from, to, ok := copiedObject(cwd, argv); ok {
			if c, ok := compiles[from]; ok {
				compiles[to] = c
			}
			continue
		}
		c, ok := parseCommand(cwd, argv)
		if !ok {
			continue
		}
		if c.compile {
			compiles[c.out] = c
			continue
		}
		if _, inside := t.relative(c.out); inside && exists(c.out) {
			links = append(links, c)
		}
	}

	libraries, programs, err := t.modules(links, compiles)
	if err != nil {
		return nil, err
	}
	pkg := &ir.Package{}
	if len(libraries)+len(programs) == 0 {
		return pkg, nil
	}

	compiled := map[string]bool{}
	for _, m := range slices.Concat(libraries, programs) {
		for _, u := range m.units {
			compiled[u.src] = true
		}
	}
	var deps []string
	if headers := t.internalHeaders(reads, compiled); headers != nil {
		pkg.Targets = append(pkg.Targets, *headers)
		deps = append(deps, ":"+headers.Name)
	}
	public, err := t.publicHeaders()
	if err != nil {
		return nil, err
	}
	for _, m := range libraries {
		pkg.Targets = append(pkg.Targets, m.library(deps, public)...)
	}
	for _, m := range programs {
		pkg.Targets = append(pkg.Targets, m.program(deps)...)
	}
	return pkg, nil
}

// modules determines what libraries and programs consist of.
func (t *builtTree) modules(links []*command, compiles map[string]*command) (libraries, programs []*module, err error) {
	// Of a library that was built both ways, convert the static one, but
	// only the shared one knows its dependencies.
	static, shared := map[string]*command{}, map[string]*command{}
	binaries := map[string]*command{}
	for _, c := range links {
		byName, name := binaries, filepath.Base(c.out)
		if c.archive || c.shared {
			byName, name = shared, libraryName(c.out)
			if c.archive {
				byName = static
			}
			if name == "" {
				name = filepath.Base(c.out)
			}
		}
		if other, ok := byName[name]; ok && other.out != c.out {
			return nil, nil, fmt.Errorf("both %s and %s would be named %q", other.out, c.out, name)
		}
		byName[name] = c
	}

	local := map[string]bool{}
	for _, byName := range []map[string]*command{static, shared} {
		for name := range byName {
			local[name] = true
		}
	}
	for _, name := range sortedNames(local) {
		m := &module{name: name, link: static[name]}
		if m.link == nil {
			m.link = shared[name]
		}
		dependencies := m.link
		if c, ok := shared[name]; ok {
			dependencies = c
		}
		if err := t.fill(m, dependencies, compiles, local); err != nil {
			return nil, nil, err
		}
		libraries = append(libraries, m)
	}
	for _, name := range sortedNames(binaries) {
		m := &module{name: name, link: binaries[name]}
		if local[name] {
			m.name += "_program"
		}
		if err := t.fill(m, m.link, compiles, local); err != nil {
			return nil, nil, err
		}
		programs = append(programs, m)
	}
	return libraries, programs, nil
}

// fill determines the sources and dependencies of a library or program.
func (t *builtTree) fill(m *module, dependencies *command, compiles map[string]*command, local map[string]bool) error {
	add := func(c *command) error {
		for _, src := range c.srcs {
			rel, ok := t.relative(src)
			if !ok {
				return fmt.Errorf("%s: source %s is not part of the tree", m.link.out, src)
			}
			copts, err := t.compilerFlags(c)
			if err != nil {
				return fmt.Errorf("%s: %w", src, err)
			}
			m.units = append(m.units, unit{src: rel, copts: copts, defines: c.defines})
		}
		return nil
	}
	if err := add(m.link); err != nil {
		return err
	}
	for _, obj := range m.link.objs {
		c, ok := compiles[obj]
		if !ok {
			return fmt.Errorf("%s: no command in the trace compiles %s", m.link.out, obj)
		}
		if err := add(c); err != nil {
			return err
		}
	}

	addLibrary := func(name string, fromTree bool, export *manifest.Export) error {
		needed, system := systemLibraries[name]
		switch {
		case local[name] && (fromTree || export == nil):
			if name != m.name || m.link != dependencies {
				if dep := ":" + name; dep != ":"+m.name {
					m.deps = append(m.deps, dep)
				}
			}
		case export != nil:
			m.deps = append(m.deps, export.BazelLabel)
		case needed:
			m.options = append(m.options, "-l"+name)
		case !system:
			// Don't let the linker pick whatever the system has.
			return fmt.Errorf("%s: the imports manifest has no library %q", m.link.out, name)
		}
		return nil
	}
	for _, name := range dependencies.libNames {
		if err := addLibrary(name, false, t.imports.LookupLinkLibrary(name)); err != nil {
			return err
		}
	}
	for _, p := range dependencies.libFiles {
		_, inside := t.relative(p)
		if err := addLibrary(libraryName(p), inside, t.imports.LookupArchiveBasename(p)); err != nil {
			return err
		}
	}
	if slices.Contains(dependencies.copts, "-pthread") {
		m.options = append(m.options, "-pthread")
	}
	m.deps = sliceutil.SortedUnique(m.deps)
	m.options = sliceutil.SortedUnique(m.options)
	return nil
}

// compilerFlags returns the flags to compile a file with, other than those
// that depend on Bazel's compilation mode.
func (t *builtTree) compilerFlags(c *command) ([]string, error) {
	directory := func(rel string) string {
		return filepath.ToSlash(filepath.Join(t.packagePath, rel))
	}
	var flags []string
	for i := 0; i < len(c.includes); i += 2 {
		// Directories outside of the tree belong to dependencies, whose
		// rules provide them.
		if rel, ok := t.relative(c.includes[i+1]); ok && exists(c.includes[i+1]) {
			if flag := c.includes[i]; flag == "-I" {
				flags = append(flags, flag+directory(rel))
			} else {
				flags = append(flags, flag, directory(rel))
			}
		}
	}
	for _, p := range c.forcedHdrs {
		rel, ok := t.relative(p)
		if !ok {
			return nil, fmt.Errorf("header %s is not part of the tree", p)
		}
		flags = append(flags, "-include", directory(rel))
	}
	for _, flag := range stripDefaultsRespectingIntent(c.copts, nil) {
		switch {
		case flag == "-pipe" || flag == "-static-libgcc" || strings.HasPrefix(flag, "-flto"):
			// Up to the toolchain.
		case !slices.Contains(flags, flag):
			flags = append(flags, flag)
		}
	}
	return flags, nil
}

// internalHeaders returns a library with all headers that the build read.
func (t *builtTree) internalHeaders(reads []string, compiled map[string]bool) *ir.Target {
	target := &ir.Target{
		Name:       "internal_headers",
		Kind:       ir.KindCCLibrary,
		Visibility: []string{"//visibility:private"},
	}
	for _, p := range sliceutil.SortedUnique(reads) {
		if compiled[p] || !exists(filepath.Join(t.root, p)) {
			continue
		}
		switch filepath.Ext(p) {
		case ".h", ".hh", ".hpp", ".hxx", ".H":
			target.Hdrs = append(target.Hdrs, p)
		case ".inc", ".inl", ".ipp", ".tcc", ".def", ".tbl":
			target.TextualHdrs = append(target.TextualHdrs, p)
		default:
			// Source files that others include.
			if isSourceFile(p) {
				target.TextualHdrs = append(target.TextualHdrs, p)
			}
		}
	}
	if len(target.Hdrs)+len(target.TextualHdrs) == 0 {
		return nil
	}
	return target
}

// headerSet is what a library provides to others.
type headerSet struct {
	files    []string
	includes []string
}

// publicHeaders finds the files of the tree that got installed as headers, and
// the directories in which others need to look for them.
func (t *builtTree) publicHeaders() (headerSet, error) {
	var set headerSet
	if t.installRoot == "" {
		return set, nil
	}
	type candidate struct {
		rel  string
		body []byte
	}
	candidates := map[string][]candidate{}
	err := filepath.WalkDir(t.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := t.relative(p)
		if d.IsDir() && d.Name() == ".git" || p == t.installRoot {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			candidates[d.Name()] = append(candidates[d.Name()], candidate{rel: rel})
		}
		return nil
	})
	if err != nil {
		return set, err
	}
	err = filepath.WalkDir(t.installRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		installed, _ := filepath.Rel(t.installRoot, p)
		_, name, ok := strings.Cut("/"+filepath.ToSlash(installed), "/include/")
		if !ok {
			return nil
		}
		// Links may be absolute, which are relative to the installation.
		if target, err := os.Readlink(p); err == nil && filepath.IsAbs(target) {
			p = filepath.Join(t.installRoot, target)
		}
		if info, err := os.Stat(p); errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		best, bestLength := "", 0
		for i, c := range candidates[filepath.Base(p)] {
			if c.body == nil {
				if c.body, err = os.ReadFile(filepath.Join(t.root, c.rel)); err != nil {
					return err
				}
				candidates[filepath.Base(p)][i] = c
			}
			if n := commonSuffix(c.rel, name); n > bestLength && bytes.Equal(c.body, body) {
				best, bestLength = c.rel, n
			}
		}
		if best == "" {
			return fmt.Errorf("installed header %s is not a file of the tree", installed)
		}
		set.files = append(set.files, best)
		directory := strings.Split(best, "/")
		set.includes = append(set.includes, filepath.ToSlash(filepath.Join(append([]string{"."}, directory[:len(directory)-bestLength]...)...)))
		return nil
	})
	set.files = sliceutil.SortedUnique(set.files)
	set.includes = sliceutil.SortedUnique(set.includes)
	return set, err
}

// commonSuffix returns how many components two paths have in common at the end.
func commonSuffix(a, b string) int {
	x, y := strings.Split(a, "/"), strings.Split(b, "/")
	n := 0
	for n < len(x) && n < len(y) && x[len(x)-1-n] == y[len(y)-1-n] {
		n++
	}
	return n
}

// objects returns libraries for all sources of a module, one for each set of
// flags. Applying flags to files that others need would not only be
// inaccurate: code for optional features of processors has flags that let the
// compiler use these, which is fatal elsewhere.
func (m *module) objects(deps []string, always bool) []ir.Target {
	var targets []ir.Target
	index := map[string]int{}
	seen := map[string]bool{}
	for _, u := range m.units {
		defines := sliceutil.SortedUnique(u.defines)
		key := strings.Join(u.copts, "\x00") + "\x01" + strings.Join(defines, "\x00")
		if seen[key+"\x01"+u.src] {
			continue
		}
		seen[key+"\x01"+u.src] = true
		i, ok := index[key]
		if !ok {
			i = len(targets)
			index[key] = i
			targets = append(targets, ir.Target{
				Name:         fmt.Sprintf("%s_objects_%d", m.name, i),
				Kind:         ir.KindCCLibrary,
				Copts:        u.copts,
				LocalDefines: defines,
				Deps:         append(slices.Clone(deps), m.deps...),
				Linkstatic:   true,
				Visibility:   []string{"//visibility:private"},
			})
		}
		targets[i].Srcs = append(targets[i].Srcs, u.src)
	}
	for i := range targets {
		sort.Strings(targets[i].Srcs)
		// Archives that need each other can't be ordered.
		targets[i].Alwayslink = always || len(targets) > 1
	}
	return targets
}

// library returns the targets of a library: one that others depend on, and the
// ones that compile its sources. Those are separate, as GCC ignores -I flags
// for directories that are also in includes, which would affect their order.
func (m *module) library(deps []string, public headerSet) []ir.Target {
	targets := m.objects(deps, false)
	main := ir.Target{
		Name:       m.name,
		Kind:       ir.KindCCLibrary,
		Hdrs:       public.files,
		Includes:   public.includes,
		Deps:       slices.Clone(m.deps),
		LinkOpts:   m.options,
		Linkstatic: true,
		Visibility: []string{"//visibility:public"},
	}
	for _, t := range targets {
		main.Deps = append(main.Deps, ":"+t.Name)
	}
	sort.Strings(main.Deps)
	return append(targets, main)
}

func (m *module) program(deps []string) []ir.Target {
	targets := m.objects(deps, true)
	main := ir.Target{
		Name:       m.name,
		Kind:       ir.KindCCBinary,
		LinkOpts:   m.options,
		Visibility: []string{"//visibility:public"},
	}
	if len(targets) == 1 {
		main.Srcs = targets[0].Srcs
		main.Copts = targets[0].Copts
		main.LocalDefines = targets[0].LocalDefines
		main.Deps = targets[0].Deps
		return []ir.Target{main}
	}
	for _, t := range targets {
		main.Deps = append(main.Deps, ":"+t.Name)
	}
	return append(targets, main)
}

// exports returns the manifest that lets other elements find the libraries,
// under all names that they got installed with.
func (t *builtTree) exports(pkg *ir.Package) (*manifest.Imports, error) {
	names := map[string][]string{}
	if t.installRoot != "" {
		err := filepath.WalkDir(t.installRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !isLibraryFile(p) {
				return err
			}
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil
			}
			name := libraryName(resolved)
			names[name] = append(names[name], libraryName(p))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	element := &manifest.Element{Name: filepath.Base(t.packagePath)}
	for _, target := range pkg.Targets {
		if target.Kind != ir.KindCCLibrary || !slices.Contains(target.Visibility, "//visibility:public") {
			continue
		}
		if t.installRoot != "" && names[target.Name] == nil {
			continue
		}
		element.Exports = append(element.Exports, &manifest.Export{
			CMakeTarget:   element.Name + "::" + target.Name,
			BazelLabel:    "//" + filepath.ToSlash(t.packagePath) + ":" + target.Name,
			LinkLibraries: sliceutil.SortedUnique(append(names[target.Name], target.Name)),
		})
	}
	return &manifest.Imports{Version: 1, Elements: []*manifest.Element{element}}, nil
}

func sortedNames[V any](m map[string]V) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func writeJSON(path string, value any) error {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(body, '\n'), 0o644)
}
