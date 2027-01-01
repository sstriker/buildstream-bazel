package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/cclang"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// builtTree converts a trace with the tree that the build ran in at hand, in
// the state in which the build left it (--built-tree). In contrast to the
// other mode, which only has the trace, this yields rules that compile in a
// sandbox: with headers, include directories, and flags that differ between
// the files of a library. Generated files are part of the tree as well, so the
// rules refer to them like to any other source, other than what generated.go is
// about.
//
// Knowing what a build left behind also tells programs of the project apart
// from those that a configure script compiles to test the system, as these are
// gone by then. Of compiled code, it suffices that empty files exist.
//
// Libraries and programs that can't be converted faithfully are left out, and
// reported as such.
type builtTree struct {
	// tests has what a dry run of these found out.
	tests []testrun.Run
	// commandTests are those that run a command like that of a recipe.
	commandTests []*commandTest

	// root is the absolute path of the tree.
	root string
	// packagePath is where compilers find the tree, relative to their
	// working directory. It prefixes -I flags.
	packagePath string
	imports     *manifest.Resolver
	environment buildEnvironment
	// refused has the reasons for not converting things that the build linked.
	refused []refusal
	// targets has the names of the targets of libraries, by absolute path.
	targets map[string]string
	// shared has what makes these shared libraries, by the name of the target, and
	// sharedLinks the commands.
	shared      map[string]*sharedLibrary
	sharedLinks map[string]*command
	// converted has all libraries and programs that have a target.
	converted []*module
	// processes is what --processes has, or nil.
	processes *processes
	// needed has the sources that aren't there, but that have to be.
	needed []string
	// altered has the files that makeIncludesRelative changed.
	altered map[string]bool
}

// buildEnvironment is what --build-environment provides: properties of the
// system on which the build ran.
type buildEnvironment struct {
	// SourceRoot is the absolute path of the tree at that time, if it differs.
	SourceRoot string `json:"source_root"`
	// Installed has the libraries that got installed, relative to the
	// directory that serves as the root, and the targets of symlinks.
	Installed map[string]string `json:"installed"`
	// PublicHeaders is the label of a library that has the installed headers.
	PublicHeaders string `json:"public_headers"`
	// Headers are those of other elements that got read.
	Headers []headerGroup `json:"headers"`
	// SystemLibraries are those that Bazel's toolchain has as well.
	SystemLibraries []string `json:"system_libraries"`
	// ToolchainCopts are options that Bazel's toolchain provides as well.
	ToolchainCopts []string `json:"toolchain_copts"`
	// WithoutLibc is whether Bazel's toolchain can't link programs, as it
	// is for building the C library.
	WithoutLibc bool `json:"without_libc"`
	// RulesRoot is where rules that generate files can create the tree. If this
	// is empty, they use a temporary directory.
	RulesRoot string `json:"rules_root"`
	// LocalIncludes is whether the attribute local_includes works. In rules_cc
	// 0.2.22, it has no effect on targets that have implementation_deps.
	LocalIncludes bool `json:"local_includes"`
	// SharedLibraries is whether to have targets for those.
	SharedLibraries bool `json:"shared_libraries"`
	// Wanted are files to have a rule for if --stand-ins matter to them, even if no
	// target uses these.
	Wanted []string `json:"wanted"`
}

// headerGroup is headers of another element.
type headerGroup struct {
	// Label is of the library that has them.
	Label string `json:"label"`
	// Root is where compilers find them, relative to their working directory.
	Root string `json:"root"`
	// Files maps the paths that the build used to those relative to Root.
	Files map[string]string `json:"files"`
}

type refusal struct {
	Output string `json:"output"`
	Reason string `json:"reason"`
}

// toolchainCoptsFeature is the feature of the toolchain that adds
// buildEnvironment.ToolchainCopts.
const toolchainCoptsFeature = "element_copts"

// command is an invocation of a compiler driver or archiver. All paths are
// absolute.
type command struct {
	cwd      string
	out      string
	srcs     []string
	objs     []string
	libFiles []string // libraries that are passed as files
	libNames []string // -l
	includes []string // -I and the like, as pairs of the flag and directory
	copts    []string // in the original order
	defines  []string
	compile  bool
	shared   bool
	// libContents has the objects of those of libFiles that got created by
	// the build.
	libContents map[string][]string
	archive     bool
	forcedHdrs  []string // -include, -imacros and -specs=, as pairs of the flag and file
	forcedNames []string // the files of forcedHdrs, as they were specified
	// linkerFlags are the arguments that the driver passes on to the linker.
	linkerFlags []string
	// precompiles is the header that this command precompiles, if any.
	precompiles string
}

// unit is a source file, together with the way in which it is compiled.
type unit struct {
	src      string
	copts    []string
	defines  []string
	features []string
	embeds   []string // files that end up in the object as they are
}

// module is a library or program that consists of object files.
type module struct {
	name    string
	link    *command
	units   []unit
	deps    []string
	options []string
	// rule is the target of a crate, which has no units.
	rule *ir.Target
	// shared has the names of targets of other modules with objects that this
	// one consists of as well.
	shared []string
	// installed is what makes it a shared library as well, if it is.
	installed *sharedLibrary
	// dynamic has the names of targets of shared libraries that it uses.
	dynamic []string
	// staticOptions are the options of static libraries that this consists of.
	staticOptions []string
	// differs is whether these may have been linked to another library than there is.
	differs bool
	// lent has the units that other modules use as well, by their identity.
	lent map[string]*loan
}

// loan is about the units of a module that the same other modules use.
type loan struct {
	users    []*module
	external []string // what the headers may come from, other than this tree
}

// identity tells whether two units are compiled in the same way.
func (u *unit) identity() string {
	return u.src + "\x01" + u.flags()
}

func (u *unit) flags() string {
	return strings.Join(u.copts, "\x00") + "\x01" + strings.Join(sliceutil.SortedUnique(u.defines), "\x00") + "\x01" + strings.Join(u.features, "\x00")
}

// shareUnits has one module compile what several consist of. Builds do so for
// objects that they put into more than one library or program, such as the
// modules of git that all of its programs have.
func shareUnits(modules []*module) {
	users := map[string][]*module{}
	for _, m := range modules {
		for i := range m.units {
			id := m.units[i].identity()
			if all := users[id]; len(all) == 0 || all[len(all)-1] != m {
				users[id] = append(all, m)
			}
		}
	}
	byName := map[string]*module{}
	for _, m := range modules {
		byName[":"+m.name] = m
	}
	loans := map[string]*loan{}
	for _, id := range sortedNames(users) {
		all := users[id]
		if len(all) == 1 {
			continue
		}
		// The one that depends on the least is the most likely to be what
		// others are based on.
		owner := all[0]
		var names []string
		for _, m := range all {
			names = append(names, m.name)
			if len(m.deps) < len(owner.deps) {
				owner = m
			}
		}
		key := strings.Join(names, "\x00")
		l, ok := loans[key]
		if !ok {
			l = &loan{external: externalDeps(owner, byName)}
			for _, m := range all {
				if m != owner {
					l.users = append(l.users, m)
				}
			}
			loans[key] = l
		}
		if owner.lent == nil {
			owner.lent = map[string]*loan{}
		}
		owner.lent[id] = l
		for _, m := range l.users {
			m.units = slices.DeleteFunc(m.units, func(u unit) bool { return u.identity() == id })
		}
	}
}

// externalDeps returns the dependencies of a module outside of the tree,
// including those of its dependencies inside. Unlike the latter, these can't
// depend on what a module lends.
func externalDeps(m *module, byName map[string]*module) []string {
	var external []string
	seen := map[*module]bool{}
	var visit func(m *module)
	visit = func(m *module) {
		if seen[m] {
			return
		}
		seen[m] = true
		for _, dep := range m.deps {
			if other, ok := byName[dep]; ok {
				visit(other)
			} else if !strings.HasPrefix(dep, ":") {
				external = append(external, dep)
			}
		}
	}
	visit(m)
	return sliceutil.SortedUnique(external)
}

// flagsWithArgument are options of GCC and Clang whose argument may be passed
// separately. The ones that are of interest are dealt with individually.
var flagsWithArgument = map[string]bool{
	"-MF": true, "-MT": true, "-MQ": true, "-MJ": true, "-Xlinker": true,
	"-Xassembler": true, "-Xpreprocessor": true, "-T": true, "-u": true,
	"-z": true, "-aux-info": true, "-dumpbase": true, "-dumpdir": true,
}

// symbolFlags returns the options for the linker that affect which symbols a
// program has, given an argument that starts with -Wl. The tests of audit wrap
// malloc(), and those of systemd have unused code that refers to missing symbols.
func symbolFlags(a string) []string {
	var result []string
	args := strings.Split(a, ",")[1:]
	for i, arg := range args {
		arg = strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-")
		name, value, hasValue := strings.Cut(arg, "=")
		switch {
		case arg == "export-dynamic" || args[i] == "-E":
			result = append(result, "-rdynamic")
		case arg == "gc-sections":
			result = append(result, "-Wl,--gc-sections")
		case name != "wrap" && name != "defsym":
		case hasValue:
			result = append(result, "-Wl,--"+name+"="+value)
		case i+1 < len(args):
			result = append(result, "-Wl,--"+name+"="+args[i+1])
		}
	}
	return result
}

// isLinkFlag reports whether an option affects how programs are linked.
func isLinkFlag(flag string) bool {
	return linkFlags[flag] || strings.HasPrefix(flag, "-Wl,")
}

// linkFlags are options that affect how programs are linked.
var linkFlags = map[string]bool{
	"-fopenmp": true, "-no-pie": true, "-nodefaultlibs": true, "-nostartfiles": true,
	"-nostdlib": true, "-pthread": true, "-rdynamic": true, "-static": true,
}

// systemLibraries are part of the toolchain.
var systemLibraries = map[string]bool{
	"atomic": true, "dl": true, "m": true, "pthread": true, "resolv": true,
	"rt": true, "stdc++": true, "util": true,
	// Every link has these, including those of glibc and GCC themselves. The
	// last one is the dynamic loader, which glibc links against explicitly.
	"c": false, "gcc": false, "gcc_s": false, "ld": false,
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
	case ".obj", ".rlib":
		// Created by other compilers, such as nasm for dav1d. Not converting
		// what uses these is better than leaving out code.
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
		return parseArchive(cwd, argv[1:])
	}
	if !isCompilerDriver(bin) {
		return nil, false
	}

	p := &driverParser{cwd: cwd, argv: argv[1:]}
	p.command.cwd = cwd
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
	// Bazel uses the same driver for all languages.
	cxx := strings.HasSuffix(strings.TrimRight(bin, "-.0123456789"), "++")
	if cxx && !slices.Contains(c.copts, "-x") && slices.ContainsFunc(c.srcs, func(p string) bool { return filepath.Ext(p) == ".c" }) {
		c.copts = append([]string{"-x", "c++"}, c.copts...)
	}
	if !c.compile {
		c.dropStartupObjects()
		if cxx {
			c.libNames = append(c.libNames, "stdc++", "m")
		}
	}
	if c.compile && c.out == "" && len(c.srcs) == 1 {
		c.out = objectOf(cwd, c.srcs[0])
	}
	// Libraries and programs may solely consist of static libraries.
	inputs := len(c.srcs) + len(c.objs)
	if !c.compile {
		inputs += len(c.libFiles)
	}
	return c, c.out != "" && inputs > 0
}

// objectOf returns the path of the object that a compiler creates by default.
func objectOf(cwd, src string) string {
	base := filepath.Base(src)
	return filepath.Join(cwd, strings.TrimSuffix(base, filepath.Ext(base))+".o")
}

// parseArchive processes the arguments of a command that adds to an archive.
func parseArchive(cwd string, args []string) (*command, bool) {
	args = withoutPlugin(args)
	if len(args) < 3 || !strings.ContainsAny(args[0], "rq") {
		return nil, false
	}
	c := &command{out: absolute(cwd, args[1]), archive: true}
	for _, a := range args[2:] {
		// The names of objects may have any extension.
		if !strings.HasPrefix(a, "-") {
			c.objs = append(c.objs, absolute(cwd, a))
		}
	}
	return c, len(c.objs) > 0
}

// withoutPlugin drops what gcc-ar adds to the arguments of ar.
func withoutPlugin(args []string) []string {
	for len(args) > 2 && args[0] == "--plugin" {
		args = args[2:]
	}
	return args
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
	case a == "-Xlinker":
		p.linkerFlags = append(p.linkerFlags, p.next())
	case a == "-z":
		p.linkerFlags = append(p.linkerFlags, a, p.next())
	case flagsWithArgument[a]:
		p.next()
	case strings.HasPrefix(a, "-M"), strings.HasPrefix(a, "-Wp,-M"):
		// Writes dependencies to a file.
	case strings.HasPrefix(a, "--sysroot="), a == "--sysroot":
		// The toolchain has its own. Building GCC sets it for libraries,
		// which its new compiler builds.
		if a == "--sysroot" {
			p.next()
		}
	case a == "-nostdinc":
		// Glibc then adds the directory with the headers of the compiler,
		// whose location is up to the toolchain.
	case a == "-x" || a == "--param" || a == "-target":
		p.copts = append(p.copts, a, p.next())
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
// specFile handles spec files of the project itself, like that of efivar.
func (p *driverParser) specFile(a string) bool {
	value, ok := strings.CutPrefix(a, "-specs=")
	if !ok || !strings.Contains(value, "/") {
		return false
	}
	p.forcedHdrs = append(p.forcedHdrs, "-specs=", absolute(p.cwd, value))
	p.forcedNames = append(p.forcedNames, value)
	return true
}

func (p *driverParser) withArgument(a string) bool {
	if value, ok := strings.CutPrefix(a, "--include="); ok {
		a = "-include" + value
	}
	if p.specFile(a) {
		return true
	}
	// Those that start with another one come first.
	for _, flag := range []string{"-include", "-imacros", "-isystem", "-iquote", "-idirafter", "-I", "-o", "-D", "-l", "-L"} {
		value, ok := strings.CutPrefix(a, flag)
		if !ok {
			continue
		}
		if value == "" {
			value = p.next()
		}
		switch flag {
		case "-include", "-imacros":
			p.forcedHdrs = append(p.forcedHdrs, flag, absolute(p.cwd, value))
			p.forcedNames = append(p.forcedNames, value)
		case "-o":
			p.out = absolute(p.cwd, value)
		case "-D":
			// This includes NDEBUG, like when converting CMake projects:
			// the assertions of xfsprogs no longer compile.
			p.defines = append(p.defines, value)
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
		p.copts = append(p.copts, symbolFlags(a)...)
		p.linkerFlags = append(p.linkerFlags, strings.Split(a, ",")[1:]...)
	case strings.HasPrefix(a, "-"):
		p.copts = append(p.copts, a)
	case isSourceFile(a):
		p.srcs = append(p.srcs, absolute(p.cwd, a))
	case isAnyObjectFile(a):
		p.objs = append(p.objs, absolute(p.cwd, a))
	case isLibraryFile(a):
		p.libFiles = append(p.libFiles, absolute(p.cwd, a))
	case isHeaderFile(a):
		p.precompiles = absolute(p.cwd, a)
	}
}

// startupObjects are those that compilers add to every program and library.
// Libtool does so explicitly for libraries written in C++.
var startupObjects = regexp.MustCompile(`^(?:[Mgr]?crt[1in]|S?crt1|crt(?:begin|end)[ST]?)\.o$`)

// dropStartupObjects has a link depend on the defaults of the compiler.
func (c *command) dropStartupObjects() {
	n := len(c.objs)
	c.objs = slices.DeleteFunc(c.objs, func(o string) bool { return startupObjects.MatchString(filepath.Base(o)) })
	if len(c.objs) < n {
		c.copts = slices.DeleteFunc(c.copts, func(f string) bool { return f == "-nostdlib" || f == "-nostartfiles" })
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
	if !isAnyObjectFile(paths[1]) && filepath.Ext(paths[1]) != ".so" {
		paths[1] = filepath.Join(paths[1], filepath.Base(paths[0]))
	}
	return paths[0], paths[1], true
}

// relative returns the path of a file relative to the tree, or ok=false if it
// is outside of it. The path is one of the build.
func (t *builtTree) relative(p string) (string, bool) {
	root := t.environment.SourceRoot
	if root == "" {
		root = t.root
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// exists returns whether the build left a file behind.
func (t *builtTree) exists(p string) bool {
	rel, ok := t.relative(p)
	if !ok {
		return false
	}
	_, err := os.Stat(filepath.Join(t.root, rel))
	return err == nil
}

// recordedCommands has the commands of a trace that are of interest.
type recordedCommands struct {
	// compiles has the command that creates an object, by its path.
	compiles map[string]*command
	// archives has the last contents of static libraries, by their path.
	archives map[string]*command
	links    []*command
	// crates has the libraries and programs that are written in Rust.
	crates []*crate
	// combined has the commands that link objects into another object.
	combined map[string]*command
	// precompiled has the headers that got precompiled, by the path under
	// which others include them.
	precompiled map[string]string
	// reads has the paths of all files that got opened.
	reads []string
}

func newRecordedCommands(trace []byte) *recordedCommands {
	r := &recordedCommands{compiles: map[string]*command{}, archives: map[string]*command{}, combined: map[string]*command{}, precompiled: map[string]string{}}
	for _, line := range strings.Split(string(trace), "\n") {
		if rest, ok := strings.CutPrefix(line, `openat(AT_FDCWD, "`); ok {
			if p, _, ok := strings.Cut(rest, `"`); ok {
				r.reads = append(r.reads, p)
			}
			continue
		}
		if argv, ok := parseExecveLine(line); ok && len(argv) > 0 {
			r.add(parseCwdAnnotation(line), argv)
		}
	}
	return r
}

func (r *recordedCommands) add(cwd string, argv []string) {
	if from, to, ok := copiedObject(cwd, argv); ok {
		if c, ok := r.compiles[from]; ok {
			r.compiles[to] = c
		}
		return
	}
	if c, ok := parseRustc(cwd, argv); ok {
		r.crates = append(r.crates, c)
		return
	}
	switch bin := filepath.Base(argv[0]); {
	case bin == "cp" || bin == "mv":
		r.replacePlaceholder(cwd, argv)
		return
	case bin == "rm":
		for _, a := range argv[1:] {
			delete(r.archives, absolute(cwd, a))
		}
		return
	case isArchiver(bin):
		if args := withoutPlugin(argv[1:]); len(args) > 1 && strings.Contains(args[0], "x") {
			r.extract(cwd, absolute(cwd, args[1]))
			return
		}
	}
	c, ok := parseCommand(cwd, argv)
	if c != nil && c.compile && c.out == "" && len(c.srcs) > 1 {
		// Compiles each of them.
		for _, src := range c.srcs {
			single := *c
			single.srcs = []string{src}
			single.out = objectOf(cwd, src)
			r.resolvePrecompiled(&single)
			r.compiles[single.out] = &single
		}
		return
	}
	if c != nil && c.precompiles != "" {
		if name, isPrecompiled := strings.CutSuffix(c.out, ".gch"); isPrecompiled {
			r.precompiled[name] = c.precompiles
			return
		}
	}
	if ok && !c.compile {
		r.resolveCombined(c)
		r.resolveLibraryFiles(c)
	}
	switch {
	case !ok:
	case c.compile:
		r.resolvePrecompiled(c)
		r.compiles[c.out] = c
	case c.archive:
		if existing, ok := r.archives[c.out]; ok {
			// Adds objects to the ones that are already there.
			for _, obj := range c.objs {
				if !slices.Contains(existing.objs, obj) {
					existing.objs = append(existing.objs, obj)
				}
			}
			return
		}
		r.archives[c.out] = c
		r.links = append(r.links, c)
	case slices.Contains(c.copts, "-r"):
		r.combined[c.out] = c
	default:
		r.links = append(r.links, c)
	}
}

// replacePlaceholder handles copies over the output of a link without any code.
// Libglycin has Meson link one, and replaces it by the library that Cargo built.
// Don't mistake other cases for that: the copy may be a stripped version.
func (r *recordedCommands) replacePlaceholder(cwd string, argv []string) {
	paths := slices.DeleteFunc(slices.Clone(argv[1:]), func(a string) bool { return strings.HasPrefix(a, "-") })
	if len(paths) != 2 {
		return
	}
	for i, c := range r.links {
		if c.out == absolute(cwd, paths[1]) && len(c.srcs)+len(c.objs)+len(c.libContents) == 0 {
			// Results in a refusal, as nothing compiles this.
			replacement := *c
			replacement.objs = []string{absolute(cwd, paths[0])}
			r.links[i] = &replacement
		}
	}
}

// resolveCombined replaces objects that consist of others by these. Glibc does
// so for the code that starts programs.
func (r *recordedCommands) resolveCombined(c *command) {
	var objs []string
	for _, obj := range c.objs {
		if combined, ok := r.combined[obj]; ok && len(combined.srcs) == 0 {
			objs = append(objs, combined.objs...)
		} else {
			objs = append(objs, obj)
		}
	}
	c.objs = objs
}

// resolvePrecompiled has a compilation include the headers themselves, instead
// of their precompiled counterparts. These can be in another directory, in
// which there is no such header.
func (r *recordedCommands) resolvePrecompiled(c *command) {
	for i := 1; i < len(c.forcedHdrs); i += 2 {
		candidates := []string{c.forcedHdrs[i]}
		for j := 1; j < len(c.includes); j += 2 {
			candidates = append(candidates, filepath.Join(c.includes[j], c.forcedNames[i/2]))
		}
		for _, candidate := range candidates {
			if header, ok := r.precompiled[candidate]; ok {
				c.forcedHdrs[i] = header
				break
			}
		}
	}
}

// resolveLibraryFiles looks up what the files that a link uses consist of, as
// builds may remove or replace them later on.
func (r *recordedCommands) resolveLibraryFiles(c *command) {
	c.libContents = map[string][]string{}
	c.libFiles = slices.DeleteFunc(c.libFiles, func(p string) bool {
		if _, ok := r.compiles[p]; ok {
			// An object, regardless of its name. Readline uses .so for
			// ones that are position independent.
			c.objs = append(c.objs, p)
			return true
		}
		if archive, ok := r.archives[p]; ok {
			c.libContents[p] = slices.Clone(archive.objs)
		}
		return false
	})
}

// extract has the objects of an archive in another directory as well. Libtool
// does this to combine static libraries.
func (r *recordedCommands) extract(cwd, archive string) {
	if a, ok := r.archives[archive]; ok {
		for _, obj := range a.objs {
			if c, ok := r.compiles[obj]; ok {
				r.compiles[filepath.Join(cwd, filepath.Base(obj))] = c
			}
		}
	}
}

// convert returns the targets for everything that the build left behind.
func (t *builtTree) convert(trace []byte) *ir.Package {
	commands := newRecordedCommands(trace)
	byRust := map[string]bool{}
	for _, c := range commands.crates {
		for _, kind := range c.types {
			byRust[c.output(kind)] = true
		}
	}
	links := slices.DeleteFunc(slices.Clone(commands.links), func(c *command) bool {
		// Libtool doesn't clean up all that configure scripts do. Rustc runs
		// a compiler to link.
		return !t.exists(c.out) || strings.HasPrefix(filepath.Base(c.out), "conftest") || byRust[c.out]
	})
	for _, out := range sortedNames(commands.combined) {
		if output, ok := t.relative(out); ok && t.exists(out) {
			t.refused = append(t.refused, refusal{Output: output, Reason: "combines objects into another one"})
		}
	}
	libraries, programs := t.modules(links, commands.compiles, t.rustTargets(commands.crates))
	pkg := &ir.Package{}
	if t.processes != nil {
		names := map[string]string{}
		for _, m := range programs {
			if name, ok := t.relative(m.link.out); ok {
				names[name] = m.name
				if wrapper := libtoolWrapper(name); wrapper != "" {
					names[wrapper] = m.name
				}
			}
		}
		t.processes.analyze(commands, names)
		defer func() { t.needed = t.processes.addRules(pkg) }()
	}
	if len(libraries)+len(programs) == 0 {
		return pkg
	}

	compiled := map[string]bool{}
	directories := map[string]bool{}
	forced := map[string]bool{}
	for _, m := range slices.Concat(libraries, programs) {
		for _, u := range m.units {
			compiled[u.src] = true
			for _, file := range u.embeds {
				forced[file] = true
			}
			for i, flag := range u.copts {
				file, specs := strings.CutPrefix(flag, "-specs=")
				if specs || i > 0 && (u.copts[i-1] == "-include" || u.copts[i-1] == "-imacros") {
					forced[strings.TrimPrefix(file, t.packagePath+"/")] = true
				}
				if d, ok := strings.CutPrefix(flag, "-I"+t.packagePath+"/"); ok {
					directories[d] = true
				}
			}
		}
	}
	var deps []string
	for _, group := range t.environment.Headers {
		deps = append(deps, group.Label)
	}
	if headers := t.internalHeaders(commands.reads, compiled, forced, sortedNames(directories)); headers != nil {
		pkg.Targets = append(pkg.Targets, *headers)
		deps = append(deps, ":"+headers.Name)
	}
	shareUnits(slices.Concat(libraries, programs))
	// What is shared has to be known before the first that uses it.
	objects := map[*module][]ir.Target{}
	for _, m := range libraries {
		objects[m] = t.objects(m, deps, false)
	}
	for _, m := range programs {
		objects[m] = t.objects(m, deps, true)
	}
	var targets []ir.Target
	for _, m := range libraries {
		targets = append(append(targets, objects[m]...), m.library(objects[m], t.environment.PublicHeaders, t.tags(m, true))...)
	}
	for _, m := range programs {
		targets = append(targets, m.program(objects[m])...)
	}
	pkg.Targets = append(pkg.Targets, objectFiles(targets)...)
	return pkg
}

var invalidInNames = regexp.MustCompile(`[^\w.+-]|^[.+-]`)

// uniqueName returns the name of a target for the output of a link. If others
// have it already, such as programs of tests that are all called "main", it
// includes that of the directory.
func (t *builtTree) uniqueName(name string, c *command, taken map[string]*command) string {
	// Like that of the program called "[".
	name = invalidInNames.ReplaceAllString(name, "_")
	rel, _ := t.relative(c.out)
	for _, d := range slices.Backward(strings.Split(filepath.Dir(rel), "/")) {
		if strings.HasPrefix(d, ".") {
			// The one that Libtool uses, or the root of the tree.
			continue
		}
		if other, ok := taken[name]; !ok || other.out == c.out {
			break
		}
		// Ruby has a directory called "-test-".
		name = invalidInNames.ReplaceAllString(d, "_") + "_" + name
	}
	return name
}

// modules determines what libraries and programs consist of.
func (t *builtTree) modules(links []*command, compiles map[string]*command, rust []*rustTarget) (libraries, programs []*module) {
	// Of a library that was built both ways, convert the static one, but
	// only the shared one knows its dependencies.
	static, shared := map[string]*command{}, map[string]*command{}
	binaries := map[string]*command{}
	// Which ones of equal names get another one should not depend on the
	// order of a parallel build.
	links = slices.Clone(links)
	slices.SortStableFunc(links, func(a, b *command) int { return strings.Compare(a.out, b.out) })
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
		byName[t.uniqueName(name, c, byName)] = c
	}

	local := map[string]bool{}
	t.targets = map[string]string{}
	for _, byName := range []map[string]*command{static, shared} {
		for name, c := range byName {
			local[name] = true
			t.targets[c.out] = name
		}
	}
	aliases := t.linkedNames(shared, local)
	t.sharedLinks = shared
	t.addSharedLibraries(shared)
	t.addRustNames(rust, aliases, slices.Concat(sortedNames(local), sortedNames(binaries)))
	fill := func(m *module, dependencies *command) bool {
		same := m.link == dependencies
		dependencies = resolveCopies(dependencies, m.link, static, compiles)
		if same {
			m.link = dependencies
		}
		err := t.fill(m, dependencies, compiles, aliases)
		if err != nil {
			output, _ := t.relative(m.link.out)
			t.refused = append(t.refused, refusal{Output: output, Reason: err.Error()})
		}
		return err == nil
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
		m.installed = t.shared[name]
		if fill(m, dependencies) {
			libraries = append(libraries, m)
		}
	}
	if t.environment.WithoutLibc {
		for _, name := range sortedNames(binaries) {
			output, _ := t.relative(binaries[name].out)
			t.refused = append(t.refused, refusal{Output: output, Reason: "the toolchain has no C library to link programs with"})
		}
		binaries = nil
	}
	for _, name := range sortedNames(binaries) {
		m := &module{name: name, link: binaries[name]}
		if local[name] {
			m.name += "_program"
		}
		if fill(m, m.link) {
			programs = append(programs, m)
		}
	}
	for _, target := range rust {
		m, err := t.rustModule(target, aliases)
		if err != nil {
			output, _ := t.relative(m.link.out)
			t.refused = append(t.refused, refusal{Output: output, Reason: err.Error()})
			continue
		}
		libraries = append(libraries, m)
	}
	libraries, programs = t.dropDependents(libraries, programs)
	addIndirect(libraries, programs)
	t.converted = slices.Concat(libraries, programs)
	return libraries, programs
}

// linkedNames maps the names that libraries of the tree can be linked by to
// those of their targets. Symlinks to shared libraries add names, as the ones
// of Binutils include a version.
func (t *builtTree) linkedNames(shared map[string]*command, local map[string]bool) map[string]string {
	names := map[string]string{}
	for name := range local {
		names[name] = name
	}
	for _, name := range sortedNames(shared) {
		rel, _ := t.relative(shared[name].out)
		output := filepath.Join(t.root, rel)
		entries, _ := os.ReadDir(filepath.Dir(output))
		for _, entry := range entries {
			alias := libraryName(entry.Name())
			if entry.Type()&os.ModeSymlink == 0 || alias == "" || names[alias] != "" {
				continue
			}
			if target, err := os.Readlink(filepath.Join(filepath.Dir(output), entry.Name())); err == nil && target == filepath.Base(output) {
				names[alias] = name
			}
		}
	}
	return names
}

// sourcesOf returns the source files that objects got compiled from.
func sourcesOf(objs []string, compiles map[string]*command) []string {
	var srcs []string
	for _, obj := range objs {
		if c, ok := compiles[obj]; ok {
			srcs = append(srcs, c.srcs...)
		}
	}
	return sliceutil.SortedUnique(srcs)
}

// resolveCopies returns a link that uses the static libraries that are part of
// the tree. Builds may create ones with position independent code just for the
// sake of a shared library. If another one has the same sources, use that one,
// or none if that is the library itself. Otherwise, use their objects.
func resolveCopies(c, self *command, static map[string]*command, compiles map[string]*command) *command {
	result := *c
	result.objs, result.libFiles = slices.Clone(c.objs), nil
	for _, p := range c.libFiles {
		objs, ok := c.libContents[p]
		if !ok {
			result.libFiles = append(result.libFiles, p)
			continue
		}
		srcs := sourcesOf(objs, compiles)
		present, same := false, ""
		for _, name := range sortedNames(static) {
			archive := static[name]
			present = present || archive.out == p
			if same == "" && archive.out != p && slices.Equal(srcs, sourcesOf(archive.objs, compiles)) {
				same = archive.out
			}
		}
		switch {
		case self.archive && slices.Equal(srcs, sourcesOf(self.objs, compiles)):
		case present:
			result.libFiles = append(result.libFiles, p)
		case same != "":
			result.libFiles = append(result.libFiles, same)
		default:
			result.objs = append(result.objs, objs...)
		}
	}
	return &result
}

// dropDependents leaves out what depends on libraries that can't be converted.
func (t *builtTree) dropDependents(libraries, programs []*module) ([]*module, []*module) {
	for {
		available := map[string]bool{}
		for _, m := range libraries {
			available[":"+m.name] = true
		}
		dropped := false
		lacksDependency := func(m *module) bool {
			for _, dep := range m.deps {
				if strings.HasPrefix(dep, ":") && !available[dep] {
					output, _ := t.relative(m.link.out)
					t.refused = append(t.refused, refusal{Output: output, Reason: "depends on " + dep[1:]})
					dropped = true
					return true
				}
			}
			return false
		}
		libraries = slices.DeleteFunc(libraries, lacksDependency)
		programs = slices.DeleteFunc(programs, lacksDependency)
		if !dropped {
			return libraries, programs
		}
	}
}

// fill determines the sources and dependencies of a library or program.
func (t *builtTree) fill(m *module, dependencies *command, compiles map[string]*command, local map[string]string) error {
	add := func(c *command) error {
		for _, src := range c.srcs {
			rel, ok := t.relative(src)
			if !ok {
				return fmt.Errorf("source %s is not part of the tree", src)
			}
			if !t.exists(src) {
				return fmt.Errorf("source %s no longer exists", rel)
			}
			copts, features, err := t.compilerFlags(c)
			if err != nil {
				return fmt.Errorf("%s: %w", src, err)
			}
			embeds, err := t.embeddedFiles(c, rel)
			if err != nil {
				return err
			}
			if flag := "-I" + t.directory(c.cwd); len(embeds) > 0 && !slices.Contains(copts, flag) {
				// The assembler also searches these directories.
				copts = append(copts, flag)
			}
			m.units = append(m.units, unit{src: rel, copts: copts, defines: t.movedHeaders(c), features: features, embeds: embeds})
		}
		return nil
	}
	if err := add(m.link); err != nil {
		return err
	}
	for _, obj := range m.link.objs {
		c, ok := compiles[obj]
		if !ok {
			return fmt.Errorf("no command in the trace compiles %s", obj)
		}
		if err := add(c); err != nil {
			return err
		}
	}

	static := slices.Contains(dependencies.copts, "-static")
	for _, name := range dependencies.libNames {
		export := t.imports.LookupLinkLibrary(name)
		if err := t.addLibrary(m, name, local[name], false, export); err != nil {
			return err
		}
		if !static {
			t.addDynamic(m, local[name], false, export)
		}
	}
	for _, p := range dependencies.libFiles {
		_, inside := t.relative(p)
		name := libraryName(p)
		target, ok := t.targets[p]
		if !ok {
			target = local[name]
		}
		export := t.imports.LookupArchiveBasename(p)
		if err := t.addLibrary(m, name, target, inside, export); err != nil {
			return err
		}
		if strings.Contains(filepath.Base(p), ".so") {
			t.addDynamic(m, target, inside, export)
		}
	}
	for _, flag := range dependencies.copts {
		if flag == "-pthread" || flag == "-fopenmp" || isLinkFlag(flag) && !m.link.shared && !m.link.archive {
			m.options = append(m.options, flag)
		}
	}
	if t.environment.SharedLibraries && !m.link.shared && !m.link.archive {
		m.options = append(m.options, t.searchedDirectories(m.link)...)
	}
	m.deps = sliceutil.SortedUnique(m.deps)
	m.dynamic = sliceutil.SortedUnique(m.dynamic)
	m.options = sliceutil.SortedUnique(m.options)
	return nil
}

// addLibrary adds a library that a link refers to. Target is that of the tree
// with the same name, if any.
func (t *builtTree) addLibrary(m *module, name, target string, fromTree bool, export *manifest.Export) error {
	needed, system := systemLibraries[name]
	switch {
	case system && !needed:
		// Except for these, which tend to need parts of it. Valgrind does.
		freestanding := slices.Contains(m.link.copts, "-nostdlib") || slices.Contains(m.link.copts, "-nodefaultlibs")
		if freestanding && !m.link.shared && !m.link.archive && name != "ld" {
			m.options = append(m.options, "-l"+name)
		}
	case target != "" && (fromTree || export == nil):
		if target != m.name {
			m.deps = append(m.deps, ":"+target)
		}
	case export != nil:
		m.deps = append(m.deps, export.BazelLabel)
	case needed || !system && slices.Contains(t.environment.SystemLibraries, name):
		m.options = append(m.options, "-l"+name)
	case !system:
		// Don't let the linker pick whatever the system has.
		return fmt.Errorf("the imports manifest has no library %q", name)
	}
	return nil
}

var incbinDirective = regexp.MustCompile(`(?m)\.incbin[ \t]+"([^"\n]+)"`)

// embeddedFiles returns the files that assembly code includes as they are. Das
// U-Boot has programs that it embeds in others.
func (t *builtTree) embeddedFiles(c *command, src string) ([]string, error) {
	if ext := filepath.Ext(src); ext != ".S" && ext != ".s" {
		return nil, nil
	}
	body, err := os.ReadFile(filepath.Join(t.root, src))
	if err != nil {
		return nil, err
	}
	var files []string
	for _, match := range incbinDirective.FindAllSubmatch(body, -1) {
		file, ok := t.relative(absolute(c.cwd, string(match[1])))
		if !ok || !t.exists(absolute(c.cwd, string(match[1]))) {
			// Possibly in code that isn't used.
			continue
		}
		if t.isEmpty(file) {
			return nil, fmt.Errorf("source %s embeds %s, which the build creates", src, file)
		}
		files = append(files, file)
	}
	return files, nil
}

// directory returns the path of a directory of the tree, relative to where
// Bazel runs commands.
func (t *builtTree) directory(p string) string {
	rel, _ := t.relative(p)
	return filepath.ToSlash(filepath.Join(t.packagePath, rel))
}

// includeDirectories returns where to find what was in an include directory.
func (t *builtTree) includeDirectories(p string) []string {
	if rel, ok := t.relative(p); ok {
		if t.exists(p) {
			return []string{filepath.ToSlash(filepath.Join(t.packagePath, rel))}
		}
		return nil
	}
	if p == "/usr/include" {
		// Like GCC, don't let this affect the order.
		return nil
	}
	var directories []string
	for _, group := range t.environment.Headers {
		for file, moved := range group.Files {
			name, ok := strings.CutPrefix(file, p+"/")
			if !ok {
				continue
			}
			if directory, ok := strings.CutSuffix(moved, "/"+name); ok {
				directories = append(directories, group.Root+"/"+directory)
				break
			}
		}
	}
	return directories
}

// useLocalIncludes has targets say which directories of their package they search,
// instead of passing flags with a path that depends on where the package is. Only
// those that come first can, as the attribute comes before all flags.
func (t *builtTree) useLocalIncludes(pkg *ir.Package) {
	for i := range pkg.Targets {
		target := &pkg.Targets[i]
		for len(target.Copts) > 0 {
			directory, ok := strings.CutPrefix(target.Copts[0], "-I")
			if !ok {
				break
			}
			// The attribute is about generated files as well.
			directory, generated := strings.CutPrefix(directory, generatedDirectory)
			rel, ok := strings.CutPrefix(directory+"/", t.packagePath+"/")
			if !ok {
				break
			}
			if rel = path.Clean(rel); !generated || !slices.Contains(target.LocalIncludes, rel) {
				target.LocalIncludes = append(target.LocalIncludes, rel)
			}
			target.Copts = target.Copts[1:]
		}
	}
}

// forcedHeaders returns the flags for files that aren't included by the code.
func (t *builtTree) forcedHeaders(c *command) (flags []string, err error) {
	for i := 0; i < len(c.forcedHdrs); i += 2 {
		header := c.forcedHdrs[i+1]
		// Compilers look for these like for any other header.
		name := c.forcedNames[i/2]
		for j := 1; j < len(c.includes) && !t.exists(header); j += 2 {
			if p := filepath.Join(c.includes[j], name); t.exists(p) {
				header = p
			}
		}
		if !filepath.IsAbs(name) && !t.exists(header) {
			// One of the compiler itself, like the cet.h that glibc uses.
			flags = append(flags, c.forcedHdrs[i], name)
			continue
		}
		rel, ok := t.relative(header)
		if !ok {
			return nil, fmt.Errorf("header %s is not part of the tree", header)
		}
		file := filepath.ToSlash(filepath.Join(t.packagePath, rel))
		if flag := c.forcedHdrs[i]; strings.HasSuffix(flag, "=") {
			flags = append(flags, flag+file)
		} else {
			flags = append(flags, flag, file)
		}
	}
	return flags, nil
}

// compilerFlags returns the flags to compile a file with, and the features of
// the toolchain that complete these.
func (t *builtTree) compilerFlags(c *command) (flags, features []string, err error) {
	for i := 0; i < len(c.includes); i += 2 {
		for _, directory := range t.includeDirectories(c.includes[i+1]) {
			if flag := c.includes[i]; flag == "-I" {
				flags = append(flags, flag+directory)
			} else {
				flags = append(flags, flag, directory)
			}
		}
	}
	forced, err := t.forcedHeaders(c)
	if err != nil {
		return nil, nil, err
	}
	flags = append(flags, forced...)
	copts, provided := c.copts, t.environment.ToolchainCopts
	if len(provided) > 0 {
		if subset(provided, copts) {
			copts = slices.DeleteFunc(slices.Clone(copts), func(flag string) bool { return slices.Contains(provided, flag) })
		} else {
			features = []string{"-" + toolchainCoptsFeature}
		}
	}
	for i := 0; i < len(copts); i++ {
		flag := copts[i]
		switch {
		case flag == "-x" || flag == "--param" || flag == "-target":
			i++
			flags = append(flags, flag, copts[i])
		case flag == "-pipe" || flag == "-fpch-preprocess" || flag == "-static-libgcc" || strings.HasPrefix(flag, "-flto"):
			// Up to the toolchain.
		case cclang.WarnsOfMissingIncludeDirs(flag):
		case strings.EqualFold(flag, "-fpic") || strings.EqualFold(flag, "-fpie"):
			// Depends on what Bazel links the object into.
		case isLinkFlag(flag) && flag != "-pthread" && flag != "-fopenmp":
		case len(provided) == 0 && isDefaultToolchainFlag(flag):
			// Depends on Bazel's compilation mode.
		case !slices.Contains(flags, flag):
			flags = append(flags, flag)
		}
	}
	return flags, features, nil
}

// movedHeaders returns the definitions of a compilation. Those for
// "#include NAME" with an absolute path refer to an include directory instead.
func (t *builtTree) movedHeaders(c *command) []string {
	defines := slices.Clone(c.defines)
	for i, define := range defines {
		name, value, _ := strings.Cut(define, "=")
		p := strings.Trim(value, `"`)
		if !filepath.IsAbs(p) || !isHeaderFile(p) || !t.exists(p) {
			continue
		}
		for j := 1; j < len(c.includes); j += 2 {
			if rel, ok := strings.CutPrefix(p, c.includes[j]+"/"); ok {
				defines[i] = fmt.Sprintf("%s=%q", name, rel)
				break
			}
		}
	}
	return defines
}

// subset returns whether b has all elements of a.
func subset(a, b []string) bool {
	return !slices.ContainsFunc(a, func(s string) bool { return !slices.Contains(b, s) })
}

// internalHeaders returns a library with all headers that the build read.
func (t *builtTree) internalHeaders(reads []string, compiled, forced map[string]bool, directories []string) *ir.Target {
	target := &ir.Target{
		Name:       "internal_headers",
		Kind:       ir.KindCCLibrary,
		Visibility: []string{"//visibility:private"},
	}
	reads = slices.DeleteFunc(sliceutil.SortedUnique(slices.Concat(reads, sortedNames(forced))), func(p string) bool {
		info, err := os.Stat(filepath.Join(t.root, p))
		// Libtool's script to run a program doesn't have an extension either.
		return err != nil || !info.Mode().IsRegular() || t.processes != nil && t.processes.programs[p] != ""
	})
	t.makeIncludesRelative(reads)
	included, parents := t.includedNames(reads)
	reads = sliceutil.SortedUnique(append(reads, t.linkedHeaders(reads, included)...))
	for _, p := range reads {
		switch {
		case isHeaderFile(p):
			target.Hdrs = append(target.Hdrs, p)
		case included[filepath.Base(p)] && !t.isEmpty(p), !compiled[p] && isTextualHeader(p), forced[p]:
			// This may include files that are also compiled by
			// themselves, and ones with any other extension.
			target.TextualHdrs = append(target.TextualHdrs, p)
		}
	}
	if parents {
		target.Hdrs = append(target.Hdrs, t.placeholders(directories, slices.Concat(target.Hdrs, target.TextualHdrs))...)
	}
	if len(target.Hdrs)+len(target.TextualHdrs) == 0 {
		return nil
	}
	return target
}

// placeholders creates headers in include directories that have none. If code
// includes "../x.h", those need to exist, whereas Bazel only creates directories
// that have files.
func (t *builtTree) placeholders(directories, headers []string) []string {
	var created []string
	for _, d := range directories {
		if slices.ContainsFunc(headers, func(h string) bool { return strings.HasPrefix(h, d+"/") }) {
			continue
		}
		p := d + "/directory_exists.h"
		if err := os.WriteFile(filepath.Join(t.root, p), nil, 0o644); err == nil {
			created = append(created, p)
		}
	}
	return created
}

// isEmpty returns whether a file has no contents, like the ones that stand for
// compiled code, whose names may be equal to those of included files.
func (t *builtTree) isEmpty(p string) bool {
	info, err := os.Stat(filepath.Join(t.root, p))
	return err != nil || info.Size() == 0
}

func isHeaderFile(p string) bool {
	switch filepath.Ext(p) {
	case ".h", ".hh", ".hpp", ".hxx", ".H":
		return true
	}
	return false
}

func isTextualHeader(p string) bool {
	switch filepath.Ext(p) {
	case ".inc", ".inl", ".ipp", ".tcc", ".def", ".tbl":
		return true
	}
	return isSourceFile(p)
}

// includeDirective also matches macros whose value may be the name of a file, as
// these can be used by #include.
var includeDirective = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*(?:include(?:_next)?[ \t]*["<]([^">\n]+)[">]|define[ \t]+\w+[ \t]+["<]([^">\n]+\.[^">\n]+)[">])`)

// makeIncludesRelative changes code that includes other files of the tree by
// absolute path, as the tree may be elsewhere by now. CMake generates such
// precompiled headers.
func (t *builtTree) makeIncludesRelative(reads []string) {
	root := t.environment.SourceRoot
	if root == "" {
		root = t.root
	}
	include := regexp.MustCompile(`(?m)^([ \t]*#[ \t]*include[ \t]*)["<](` + regexp.QuoteMeta(strings.TrimSuffix(root, "/")) + `/[^">\n]+)[">]`)
	for _, p := range reads {
		if !isHeaderFile(p) && !isTextualHeader(p) {
			continue
		}
		file := filepath.Join(t.root, p)
		body, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		changed := include.ReplaceAllFunc(body, func(line []byte) []byte {
			match := include.FindSubmatch(line)
			target, _ := t.relative(string(match[2]))
			rel, err := filepath.Rel(filepath.Dir(p), target)
			if err != nil {
				return line
			}
			return fmt.Appendf(nil, "%s%q", match[1], rel)
		})
		if !bytes.Equal(body, changed) {
			if t.altered == nil {
				t.altered = map[string]bool{}
			}
			t.altered[p] = true
			// Failing to do so leaves an include that compilers report.
			_ = os.WriteFile(file, changed, 0o644)
		}
	}
}

// linkedHeaders returns additional paths of headers, by way of symlinks to
// directories that code refers to. The ones of alsa-lib include <alsa/x.h>, where
// alsa is a link to the directory that has these.
func (t *builtTree) linkedHeaders(reads []string, included map[string]bool) []string {
	var paths []string
	_ = filepath.WalkDir(t.root, func(link string, entry os.DirEntry, err error) error {
		if err != nil || entry.Type()&os.ModeSymlink == 0 || !included[entry.Name()+"/"] {
			return nil
		}
		target, err := os.Readlink(link)
		if err != nil || filepath.IsAbs(target) {
			return nil
		}
		from, _ := filepath.Rel(t.root, link)
		to := filepath.Join(filepath.Dir(from), target)
		for _, p := range reads {
			if rel, err := filepath.Rel(to, p); err == nil && isHeaderFile(p) && !strings.HasPrefix(rel, "../") {
				paths = append(paths, filepath.Join(from, rel))
			}
		}
		return nil
	})
	return paths
}

// includedNames returns the names of all files that code refers to, those of
// directories with a trailing slash, and whether any are in a parent directory. Code is what has the extension of a
// source file or header, and any other file that code includes.
func (t *builtTree) includedNames(reads []string) (names map[string]bool, parents bool) {
	names = map[string]bool{}
	scan := func(p string) {
		body, err := os.ReadFile(filepath.Join(t.root, p))
		if err != nil {
			return
		}
		for _, match := range includeDirective.FindAllSubmatch(body, -1) {
			name := string(match[1]) + string(match[2])
			names[filepath.Base(name)] = true
			if directory := filepath.Dir(name); directory != "." {
				for _, component := range strings.Split(directory, "/") {
					names[component+"/"] = true
				}
			}
			parents = parents || strings.HasPrefix(name, "../")
		}
	}
	var others []string
	for _, p := range reads {
		if isHeaderFile(p) || isTextualHeader(p) {
			scan(p)
		} else {
			others = append(others, p)
		}
	}
	for {
		var remaining []string
		for _, p := range others {
			if names[filepath.Base(p)] {
				scan(p)
			} else {
				remaining = append(remaining, p)
			}
		}
		if len(remaining) == len(others) {
			return names, parents
		}
		others = remaining
	}
}

// objects returns targets that compile the sources of a module, one for each
// set of flags, and of other modules that use the result.
func (t *builtTree) objects(m *module, deps []string, always bool) []ir.Target {
	var targets []ir.Target
	index := map[string]int{}
	seen := map[string]bool{}
	for _, u := range m.units {
		id := u.identity()
		if seen[id] {
			continue
		}
		seen[id] = true
		l := m.lent[id]
		key := u.flags()
		if l != nil {
			for _, user := range l.users {
				key += "\x01" + user.name
			}
		}
		i, ok := index[key]
		if !ok {
			i = len(targets)
			index[key] = i
			target := ir.Target{
				Name:         fmt.Sprintf("%s_objects_%d", m.name, i),
				Kind:         ir.KindCCLibrary,
				Copts:        u.copts,
				LocalDefines: sliceutil.SortedUnique(u.defines),
				Features:     u.features,
				Linkstatic:   true,
				Alwayslink:   always || l != nil,
				Visibility:   []string{"//visibility:private"},
				Tags:         t.tags(m, l != nil),
				// Don't let others see the headers of these. Bazel searches the
				// top level directories of all dependencies before anything
				// else, so libppd would include the config.h of cups.
				ImplementationDeps: append(slices.Clone(deps), m.deps...),
			}
			if l != nil {
				target.ImplementationDeps = append(slices.Clone(deps), l.external...)
				for _, user := range l.users {
					user.shared = append(user.shared, target.Name)
				}
				m.shared = append(m.shared, target.Name)
			}
			targets = append(targets, target)
		}
		targets[i].Srcs = append(targets[i].Srcs, u.src)
	}
	for i := range targets {
		sort.Strings(targets[i].Srcs)
	}
	return targets
}

// library returns the target of a library that others depend on, given those
// that compile its sources. Those are separate, as GCC ignores -I flags
// for directories that are also in includes, which would affect their order.
func (m *module) library(objects []ir.Target, publicHeaders string, tags []string) []ir.Target {
	if m.rule != nil {
		return []ir.Target{*m.rule}
	}
	main := ir.Target{
		Name:       m.name,
		Kind:       ir.KindCCLibrary,
		Deps:       slices.Clone(m.deps),
		LinkOpts:   m.options,
		Linkstatic: true,
		Visibility: []string{"//visibility:public"},
	}
	if publicHeaders != "" {
		main.Deps = append(main.Deps, publicHeaders)
	}
	names := m.objectNames(objects)
	if len(names) == 1 && len(m.shared) == 0 {
		main.Deps = append(main.Deps, ":"+names[0])
	} else {
		// Create a single archive, as ones that need each other can't
		// be ordered. Always linking them is not an option either: some
		// files are not meant to be used by all programs.
		for _, name := range names {
			main.Srcs = append(main.Srcs, ":"+name+"_files")
		}
		main.Tags = tags
	}
	sort.Strings(main.Deps)
	m.addShared(&main, names)
	return []ir.Target{main}
}

// objectNames returns the names of all targets that compile a part of a module:
// its own ones, and those of others.
func (m *module) objectNames(objects []ir.Target) []string {
	var names []string
	for _, t := range objects {
		names = append(names, t.Name)
	}
	for _, name := range m.shared {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// objectFiles adds a target after each one that compiles something of a library
// which consists of several, with the object files.
func objectFiles(targets []ir.Target) []ir.Target {
	used := map[string]bool{}
	for _, t := range targets {
		if t.Kind == ir.KindCCLibrary {
			for _, src := range t.Srcs {
				used[src] = true
			}
		}
	}
	var result []ir.Target
	for _, t := range targets {
		result = append(result, t)
		if name := t.Name + "_files"; used[":"+name] {
			result = append(result, ir.Target{
				Name:                 name,
				Kind:                 ir.KindFilegroup,
				Srcs:                 []string{":" + t.Name},
				FilegroupOutputGroup: "compilation_outputs",
				Visibility:           []string{"//visibility:private"},
			})
		}
	}
	return result
}

// program returns the target of a program, given those that compile its
// sources. If there is only one that no other module uses, the program compiles
// them itself.
func (m *module) program(objects []ir.Target) []ir.Target {
	main := ir.Target{
		Name:        m.name,
		Kind:        ir.KindCCBinary,
		LinkOpts:    m.options,
		Visibility:  []string{"//visibility:public"},
		DynamicDeps: m.dynamic,
	}
	own := slices.DeleteFunc(slices.Clone(objects), func(t ir.Target) bool { return slices.Contains(m.shared, t.Name) })
	if len(own) == 1 {
		main.Srcs = own[0].Srcs
		main.Copts = own[0].Copts
		main.LocalDefines = own[0].LocalDefines
		main.Features = own[0].Features
		main.Deps = own[0].ImplementationDeps
		objects = slices.DeleteFunc(slices.Clone(objects), func(t ir.Target) bool { return t.Name == own[0].Name })
	}
	for _, name := range m.objectNames(objects) {
		main.Deps = append(main.Deps, ":"+name)
	}
	if len(own) == 0 {
		// Those of what others compile may differ.
		main.Deps = append(main.Deps, m.deps...)
	}
	return append(objects, main)
}

// installedNames maps the names of libraries to those that others can link them
// by, which symlinks add.
func (t *builtTree) installedNames() map[string][]string {
	names := map[string][]string{}
	for path := range t.environment.Installed {
		resolved := path
		for range 40 {
			target := t.environment.Installed[resolved]
			if target == "" {
				break
			}
			if filepath.IsAbs(target) {
				resolved = strings.TrimPrefix(filepath.Clean(target), "/")
			} else {
				resolved = filepath.Join(filepath.Dir(resolved), target)
			}
		}
		name := libraryName(resolved)
		names[name] = append(names[name], libraryName(path))
	}
	return names
}

// exports returns the manifest that lets other elements find the libraries,
// under all names that they got installed with.
func (t *builtTree) exports(pkg *ir.Package) *manifest.Imports {
	names := t.installedNames()
	element := &manifest.Element{Name: filepath.Base(t.packagePath)}
	for _, target := range pkg.Targets {
		if target.Kind != ir.KindCCLibrary || !slices.Contains(target.Visibility, "//visibility:public") || names[target.Name] == nil {
			continue
		}
		element.Exports = append(element.Exports, &manifest.Export{
			CMakeTarget:   element.Name + "::" + target.Name,
			BazelLabel:    "//" + filepath.ToSlash(t.packagePath) + ":" + target.Name,
			LinkLibraries: sliceutil.SortedUnique(names[target.Name]),
		})
	}
	return &manifest.Imports{Version: 1, Elements: []*manifest.Element{element}}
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
