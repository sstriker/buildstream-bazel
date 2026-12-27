package main

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// crate is an invocation of rustc that creates a library or program. Cargo
// runs one for every package that a project uses, as do other build systems.
//
// The dependency file that rustc writes has the sources, and the environment
// variables that these refer to. What build scripts generated is part of the
// tree, and what they told Cargo is part of the arguments. There is no need to
// convert these scripts, nor the crates that only they use.
type crate struct {
	cwd      string
	name     string
	root     string // the source file that is passed to rustc
	types    []string
	outDir   string
	out      string // -o
	suffix   string // -C extra-filename
	depInfo  string // the dependency file, if its name is specified
	emits    bool   // whether it creates code
	edition  string
	features []string
	flags    []string
	linkArgs []string
	externs  [][2]string // names and files
	libs     []string    // -l
	libDirs  []string    // -L
}

// Rules of rules_rust, by the type of the crate.
var rustRules = map[string]string{
	"bin":        "rust_binary",
	"cdylib":     "rust_shared_library",
	"dylib":      "rust_library",
	"lib":        "rust_library",
	"proc-macro": "rust_proc_macro",
	"rlib":       "rust_library",
	"staticlib":  "rust_static_library",
}

// rustLongFlags have an argument that may be passed separately.
var rustLongFlags = map[string]bool{
	"--allow": true, "--cap-lints": true, "--cfg": true, "--check-cfg": true, "--codegen": true, "--color": true,
	"--crate-name": true, "--crate-type": true, "--deny": true, "--diagnostic-width": true, "--edition": true,
	"--emit": true, "--error-format": true, "--extern": true, "--forbid": true, "--force-warn": true,
	"--json": true, "--out-dir": true, "--print": true, "--remap-path-prefix": true, "--sysroot": true,
	"--target": true, "--warn": true,
}

// nextRustFlag splits the first option off the arguments of rustc, regardless
// of how its value is passed. Files have no name.
func nextRustFlag(args []string) (name, value string, rest []string) {
	a, rest := args[0], args[1:]
	argument := func() string {
		if len(rest) == 0 {
			return ""
		}
		value := rest[0]
		rest = rest[1:]
		return value
	}
	switch {
	case strings.HasPrefix(a, "--"):
		name, value, ok := strings.Cut(a, "=")
		if !ok && rustLongFlags[name] {
			value = argument()
		}
		if name == "--codegen" {
			name = "-C"
		}
		return name, value, rest
	case len(a) > 1 && a[0] == '-' && strings.IndexByte("ACDFLWZlo", a[1]) >= 0:
		if len(a) > 2 {
			return a[:2], a[2:], rest
		}
		return a, argument(), rest
	case len(a) > 1 && a[0] == '-':
		return a, "", rest
	}
	return "", a, rest
}

// parseRustc returns ok=false for commands that don't create a crate, such as
// the ones by which Cargo and build scripts find out what the compiler supports.
func parseRustc(cwd string, argv []string) (*crate, bool) {
	if len(argv) == 0 || filepath.Base(argv[0]) != "rustc" {
		return nil, false
	}
	c := &crate{cwd: cwd, emits: true, edition: "2015"}
	for args := argv[1:]; len(args) > 0; {
		var name, value string
		name, value, args = nextRustFlag(args)
		switch name {
		case "":
			if !strings.HasSuffix(value, ".rs") {
				return nil, false
			}
			c.root = absolute(cwd, value)
		case "--crate-name":
			c.name = value
		case "--crate-type":
			c.types = append(c.types, strings.Split(value, ",")...)
		case "--edition":
			c.edition = value
		case "--emit":
			c.emit(value)
		case "--out-dir":
			c.outDir = absolute(cwd, value)
		case "-o":
			c.out = absolute(cwd, value)
		case "--cfg":
			if feature, ok := strings.CutPrefix(value, `feature="`); ok {
				c.features = append(c.features, strings.TrimSuffix(feature, `"`))
			} else {
				c.flags = append(c.flags, "--cfg="+value)
			}
		case "--extern":
			c.extern(value)
		case "-L":
			kind, dir, ok := strings.Cut(value, "=")
			if !ok {
				kind, dir = "all", value
			}
			if kind == "native" || kind == "all" {
				c.libDirs = append(c.libDirs, absolute(cwd, dir))
			}
		case "-l":
			c.libs = append(c.libs, value)
		case "-C":
			c.codegen(value)
		case "-O":
			c.flags = append(c.flags, "-Copt-level=3")
		case "-g":
			c.flags = append(c.flags, "-Cdebuginfo=2")
		case "-Z":
			c.flags = append(c.flags, "-Z"+value)
		}
	}
	if len(c.types) == 0 {
		c.types = []string{"bin"}
	}
	if c.name == "" {
		c.name = strings.ReplaceAll(strings.TrimSuffix(filepath.Base(c.root), ".rs"), "-", "_")
	}
	if c.outDir == "" {
		c.outDir = cwd
	}
	return c, c.root != "" && c.emits
}

func (c *crate) emit(value string) {
	c.emits = false
	for _, kind := range strings.Split(value, ",") {
		kind, path, _ := strings.Cut(kind, "=")
		switch kind {
		case "link":
			c.emits = true
			if path != "" {
				c.out = absolute(c.cwd, path)
			}
		case "dep-info":
			if path != "" {
				c.depInfo = absolute(c.cwd, path)
			}
		}
	}
}

func (c *crate) extern(value string) {
	name, path, ok := strings.Cut(value, "=")
	if ok {
		// Options, such as priv and noprelude, precede the name.
		c.externs = append(c.externs, [2]string{name[strings.LastIndexByte(name, ':')+1:], absolute(c.cwd, path)})
	}
}

// codegen processes the -C options. The ones that are dropped are about where
// results end up, or for tools that Bazel's toolchain provides.
func (c *crate) codegen(value string) {
	switch name, argument, _ := strings.Cut(value, "="); name {
	case "extra-filename":
		c.suffix = argument
	case "ar", "incremental", "linker", "metadata", "prefer-dynamic", "rpath", "save-temps":
	case "link-arg":
		c.linkArgs = append(c.linkArgs, argument)
	case "link-args":
		c.linkArgs = append(c.linkArgs, strings.Fields(argument)...)
	default:
		c.flags = append(c.flags, "-C"+value)
	}
}

// output returns the path of the result for a type of crate.
func (c *crate) output(kind string) string {
	if c.out != "" {
		return c.out
	}
	name := c.name + c.suffix
	switch kind {
	case "bin":
		return filepath.Join(c.outDir, name)
	case "cdylib", "dylib", "proc-macro":
		return filepath.Join(c.outDir, "lib"+name+".so")
	case "staticlib":
		return filepath.Join(c.outDir, "lib"+name+".a")
	}
	return filepath.Join(c.outDir, "lib"+name+".rlib")
}

// isBuildScript returns whether Cargo compiled a build.rs.
func (c *crate) isBuildScript() bool {
	return strings.HasPrefix(c.name, "build_script_")
}

// externKey identifies a crate by its output. Crates may depend on just the
// metadata of another one, which has a different extension.
func externKey(path string) string {
	return strings.TrimSuffix(strings.TrimSuffix(path, ".rmeta"), ".rlib")
}

// rustTarget is a crate of a single type.
type rustTarget struct {
	crate *crate
	kind  string
	// name is the name of the target.
	name string
	// externs has what the crate depends on, by the names that it uses.
	externs map[string]*rustTarget
	public  bool
}

// rustTargets returns programs and libraries for other languages that the
// build left behind, and the crates that these consist of. Dependencies are
// ordered first.
func (t *builtTree) rustTargets(crates []*crate) []*rustTarget {
	byOutput := map[string]*rustTarget{}
	var roots []*rustTarget
	for _, c := range crates {
		for _, kind := range c.types {
			target := &rustTarget{crate: c, kind: kind}
			if rustRules[kind] == "" {
				continue
			}
			byOutput[externKey(c.output(kind))] = target
			if (kind == "bin" || kind == "cdylib" || kind == "staticlib") && !c.isBuildScript() && t.exists(c.output(kind)) {
				target.public = true
				roots = append(roots, target)
			}
		}
	}
	slices.SortStableFunc(roots, func(a, b *rustTarget) int {
		return strings.Compare(a.crate.output(a.kind), b.crate.output(b.kind))
	})
	var result []*rustTarget
	seen := map[*rustTarget]bool{}
	var visit func(target *rustTarget)
	visit = func(target *rustTarget) {
		if seen[target] || byOutput[externKey(target.crate.output(target.kind))] != target {
			return
		}
		seen[target] = true
		target.externs = map[string]*rustTarget{}
		for _, extern := range target.crate.externs {
			if dependency := byOutput[externKey(extern[1])]; dependency != nil {
				visit(dependency)
				target.externs[extern[0]] = dependency
			}
		}
		result = append(result, target)
	}
	for _, root := range roots {
		visit(root)
	}
	return result
}

// nameRustTargets picks names that differ from each other, and from those of
// other targets. More than one version of a crate may be in use.
func nameRustTargets(targets []*rustTarget, taken map[string]bool) {
	count := map[string]int{}
	for _, target := range targets {
		count[target.crate.name]++
	}
	taken = maps.Clone(taken)
	for _, public := range []bool{true, false} {
		for _, target := range targets {
			if target.public != public {
				continue
			}
			name := target.crate.name
			if target.crate.out != "" {
				name = filepath.Base(target.crate.out)
				if library := libraryName(target.crate.out); library != "" {
					name = library
				}
				name = strings.TrimSuffix(strings.TrimPrefix(name, "lib"), ".rlib")
			}
			name = invalidInNames.ReplaceAllString(name, "_")
			candidates := []string{name, name + map[string]string{
				"bin": "_program", "cdylib": "_shared", "staticlib": "_static"}[target.kind], name + "_crate"}
			if !public {
				candidates = []string{name, name + "_crate"}
				if count[name] > 1 && target.crate.suffix != "" {
					candidates = []string{name + target.crate.suffix}
				}
			}
			for i := 1; ; i++ {
				candidates = append(candidates, fmt.Sprintf("%s_%d", candidates[0], i))
				if free := slices.IndexFunc(candidates, func(n string) bool { return !taken[n] }); free >= 0 {
					target.name = candidates[free]
					break
				}
			}
			taken[target.name] = true
		}
	}
}

// addRustNames names the targets of crates, and adds the ones that programs in
// other languages can link to the names of libraries.
func (t *builtTree) addRustNames(targets []*rustTarget, libraries map[string]string, others []string) {
	taken := map[string]bool{}
	for _, name := range others {
		taken[name] = true
	}
	nameRustTargets(targets, taken)
	for _, target := range targets {
		if target.kind != "staticlib" && target.kind != "cdylib" {
			continue
		}
		out := target.crate.output(target.kind)
		t.targets[out] = target.name
		// Cargo provides these in another directory as well.
		if name := libraryName(out); libraries[name] == "" || target.kind == "staticlib" {
			libraries[name] = target.name
		}
	}
}

// rustModule converts a crate. Its rule is that of the module.
func (t *builtTree) rustModule(target *rustTarget, local map[string]string) (*module, error) {
	c := target.crate
	m := &module{name: target.name, link: &command{out: c.output(target.kind), shared: true}}
	srcs, data, environment, err := t.rustSources(c)
	if err != nil {
		return m, err
	}
	flags := slices.Clone(c.flags)
	if err := t.addNativeLibraries(m, c, local); err != nil {
		return m, err
	}
	flags = append(flags, m.options...)
	for i := range flags {
		flags[i] = strings.ReplaceAll(flags[i], "$", "$$")
	}
	m.options = nil

	native := slices.Clone(m.deps)
	var deps, macros []string
	aliases := map[string]string{}
	for _, name := range sortedNames(target.externs) {
		dependency := target.externs[name]
		label := ":" + dependency.name
		if dependency.kind == "proc-macro" {
			macros = append(macros, label)
		} else {
			deps = append(deps, label)
		}
		if name != dependency.crate.name {
			aliases[label] = name
		}
	}
	m.deps = sliceutil.SortedUnique(slices.Concat(native, deps, macros))

	if target.kind == "bin" || target.kind == "cdylib" {
		for _, arg := range c.linkArgs {
			before, path, found := strings.Cut(arg, "/")
			if rel, ok := t.relative("/" + path); found && ok && t.exists("/"+path) {
				// Like version scripts.
				data = append(data, rel)
				arg = before + t.directory("/"+path)
			}
			flags = append(flags, "-Clink-arg="+arg)
		}
	}
	if len(macros) > 0 {
		// These can read variables without this being recorded.
		if manifest, name := t.cargoPackage(c.root); manifest != "" {
			data = append(data, manifest)
			for key, value := range map[string]string{
				"CARGO_MANIFEST_DIR": t.rustPath(filepath.Dir(manifest)),
				"CARGO_PKG_NAME":     name,
			} {
				if _, ok := environment[key]; !ok && value != "" {
					environment[key] = value
				}
			}
		}
	}

	root, _ := t.relative(c.root)
	spec := &ir.NativeRuleSpec{Kind: rustRules[target.kind], LoadFrom: "@rules_rust//rust:defs.bzl"}
	visibility := "//visibility:private"
	if target.public {
		visibility = "//visibility:public"
	}
	spec.Attrs = []ir.NativeAttr{
		{Name: "crate_root", Str: root},
		{Name: "edition", Str: c.edition},
		{Name: "srcs", List: srcs},
		{Name: "visibility", List: []string{visibility}},
	}
	if c.name != strings.ReplaceAll(target.name, "-", "_") {
		spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: "crate_name", Str: c.name})
	}
	for name, values := range map[string][]string{
		"compile_data":    sliceutil.SortedUnique(data),
		"crate_features":  sliceutil.SortedUnique(c.features),
		"deps":            sliceutil.SortedUnique(append(native, deps...)),
		"proc_macro_deps": sliceutil.SortedUnique(macros),
		"rustc_flags":     flags,
	} {
		if len(values) > 0 {
			spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: name, List: values})
		}
	}
	for name, values := range map[string]map[string]string{"aliases": aliases, "rustc_env": environment} {
		if len(values) > 0 {
			spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: name, Dict: values})
		}
	}
	m.rule = &ir.Target{Name: target.name, Kind: ir.KindNativeRule, NativeRule: spec}
	return m, nil
}

// addNativeLibraries adds the libraries that a crate links, which are ones of
// other languages. Build scripts may have compiled them.
func (t *builtTree) addNativeLibraries(m *module, c *crate, local map[string]string) error {
	for _, lib := range c.libs {
		kind, name, ok := strings.Cut(lib, "=")
		if !ok {
			kind, name = "", lib
		}
		// Such as static:+whole-archive=foo:renamed.
		name, _, _ = strings.Cut(name, ":")
		target, fromTree := local[name], strings.HasPrefix(kind, "static")
		for _, dir := range c.libDirs {
			if found := t.targets[filepath.Join(dir, "lib"+name+".a")]; found != "" {
				target, fromTree = found, true
				break
			}
		}
		if err := t.addLibrary(m, name, target, fromTree, t.imports.LookupLinkLibrary(name)); err != nil {
			return err
		}
	}
	return nil
}

// rustPath returns how the environment of a compiler can refer to a file of
// the tree, given its relative path. Macros combine these with paths that are
// relative to a source file, so they have to be absolute.
func (t *builtTree) rustPath(p string) string {
	return "$${pwd}/" + filepath.ToSlash(filepath.Join(t.packagePath, p))
}

// rustSources returns the files that a crate consists of, and the environment
// variables that these refer to.
func (t *builtTree) rustSources(c *crate) (srcs, data []string, environment map[string]string, err error) {
	path := c.depInfo
	if path == "" {
		path = filepath.Join(c.outDir, c.name+c.suffix+".d")
	}
	rel, ok := t.relative(path)
	if !ok {
		return nil, nil, nil, fmt.Errorf("dependency file %s is not part of the tree", path)
	}
	body, err := os.ReadFile(filepath.Join(t.root, rel))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the build left no dependency file for %s", c.name)
	}
	files, variables := parseRustDependencies(string(body))
	for _, file := range files {
		file = absolute(c.cwd, file)
		rel, ok := t.relative(file)
		switch {
		case !ok:
			return nil, nil, nil, fmt.Errorf("source %s is not part of the tree", file)
		case !t.exists(file):
			return nil, nil, nil, fmt.Errorf("source %s no longer exists", rel)
		case strings.HasSuffix(rel, ".rs"):
			srcs = append(srcs, rel)
		default:
			data = append(data, rel)
		}
	}
	environment = map[string]string{}
	for name, value := range variables {
		if filepath.IsAbs(value) {
			if rel, ok := t.relative(value); ok {
				environment[name] = t.rustPath(rel)
				continue
			}
		}
		environment[name] = strings.ReplaceAll(value, "$", "$$")
	}
	return sliceutil.SortedUnique(srcs), data, environment, nil
}

// parseRustDependencies parses a file that rustc writes for Make.
func parseRustDependencies(body string) (files []string, environment map[string]string) {
	environment = map[string]string{}
	for _, line := range strings.Split(body, "\n") {
		if variable, ok := strings.CutPrefix(line, "# env-dep:"); ok {
			// Without a value if it wasn't set.
			if name, value, ok := strings.Cut(variable, "="); ok {
				environment[name] = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\\`, `\`).Replace(value)
			}
			continue
		}
		_, dependencies, ok := strings.Cut(line, ": ")
		if !ok || files != nil || strings.HasPrefix(line, "#") {
			continue
		}
		for _, file := range strings.Fields(strings.ReplaceAll(dependencies, `\ `, "\x00")) {
			files = append(files, strings.ReplaceAll(file, "\x00", " "))
		}
	}
	return files, environment
}

var packageName = regexp.MustCompile(`(?m)^\s*name\s*=\s*["']([^"'\n]+)["']`)

// cargoPackage returns the Cargo.toml that a source file belongs to, and the
// name of the package.
func (t *builtTree) cargoPackage(src string) (manifest, name string) {
	rel, ok := t.relative(src)
	for ok && rel != "." {
		rel = filepath.Dir(rel)
		body, err := os.ReadFile(filepath.Join(t.root, rel, "Cargo.toml"))
		if err != nil {
			continue
		}
		_, section, _ := strings.Cut("\n"+string(body), "\n[package]")
		section, _, _ = strings.Cut(section, "\n[")
		if match := packageName.FindStringSubmatch(section); match != nil {
			name = match[1]
		}
		return filepath.Join(rel, "Cargo.toml"), name
	}
	return "", ""
}
