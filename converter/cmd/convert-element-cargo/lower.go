package main

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/failure"
	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

const (
	rustRules  = "@rules_rust//rust:defs.bzl"
	cargoRules = "@rules_rust//cargo:defs.bzl"
)

type lowerOptions struct {
	// SourceRoot is the absolute path of the sources.
	SourceRoot string
	// PackagePath is the Bazel package that corresponds to it.
	PackagePath string
}

// lower returns a Bazel package for every package of Cargo, by the directory
// of the latter. That is the layout which rules_rust expects: build scripts
// run in the directory of their BUILD file, and macros look for files there.
// The report gets the labels of what is not just a dependency.
func lower(graph *unitGraph, meta *metadata, opts lowerOptions, out *report) (map[string]*ir.Package, error) {
	l := &lowerer{graph: graph, opts: opts, packages: map[string]*cargoPackage{}, shared: map[string]sharedFiles{}}
	for i := range meta.Packages {
		l.packages[meta.Packages[i].ID] = &meta.Packages[i]
	}
	if err := l.collect(); err != nil {
		return nil, err
	}
	l.findTested()
	l.assignNames()
	result := map[string]*ir.Package{}
	out.Targets, out.Tests = []string{}, []string{}
	at := func(dir string) *ir.Package {
		if result[dir] == nil {
			result[dir] = &ir.Package{}
		}
		return result[dir]
	}
	for _, r := range l.rules {
		at(r.dir).Targets = append(at(r.dir).Targets, l.target(r))
		switch {
		case r.kind == "rust_test":
			out.Tests = append(out.Tests, l.absoluteLabel(r))
		case r.public:
			out.Targets = append(out.Targets, l.absoluteLabel(r))
		}
	}
	for _, label := range slices.Sorted(maps.Keys(l.shared)) {
		s := l.shared[label]
		at(s.dir).Targets = append(at(s.dir).Targets, ir.Target{Name: s.name, Kind: ir.KindNativeRule, NativeRule: &ir.NativeRuleSpec{
			Kind: "filegroup",
			Attrs: []ir.NativeAttr{
				{Name: "srcs", Glob: &ir.NativeGlob{Include: s.include, Exclude: []string{"**/* *", "**/BUILD.bazel"}, AllowEmpty: true}},
			},
		}})
	}
	slices.Sort(out.Targets)
	slices.Sort(out.Tests)
	return result, nil
}

type lowerer struct {
	graph    *unitGraph
	opts     lowerOptions
	packages map[string]*cargoPackage
	// rules are in the order of the graph. byUnit has the ones that units
	// correspond to. Units of a single crate may correspond to more than one,
	// for libraries that have other types as well.
	rules  []*rule
	byUnit map[int]*rule
	// shared has files that crates use from directories of others, by label.
	shared map[string]sharedFiles
}

type sharedFiles struct {
	dir, name string
	include   []string
}

// rule is a target of Bazel.
type rule struct {
	unit *unit
	pkg  *cargoPackage
	dir  string // of the package, relative to the root
	kind string
	name string
	// crateDeps, macros and scripts are units that this one depends on.
	crateDeps, macros []dependency
	scripts           []int
	public            bool
	// forTarget is whether this ends up in what gets built, as opposed to
	// only being part of tools.
	forTarget bool
	// compiles is the unit of a build script's program.
	compiles *unit
	// programs are the units of those that a test runs.
	programs []int
	// tested is the library or program that has the code of a test, if that isn't separate.
	tested *rule
}

// collect determines which rules there are to be.
func (l *lowerer) collect() error {
	forTarget := l.unitsForTarget()
	l.byUnit = map[int]*rule{}
	seen := map[string]*rule{}
	keys := make([]string, len(l.graph.Units))
	for _, i := range l.topological() {
		u := &l.graph.Units[i]
		if u.Mode != modeBuild && u.Mode != modeRunBuildScript && u.Mode != modeTest {
			return failure.New(unsupportedCargoTarget, "%s has mode %s", u.Target.Name, u.Mode)
		}
		if isBuildScript(u) && u.Mode == modeBuild {
			// The rule for running it takes care of this.
			continue
		}
		r, err := l.newRule(u)
		if err != nil {
			return err
		}
		// Cargo compiles crates that are used by both the project and its
		// tools twice, to have different levels of optimization. For Bazel,
		// that is a matter of configurations.
		keys[i] = l.key(u, keys)
		if existing := seen[keys[i]]; existing != nil {
			existing.forTarget = existing.forTarget || forTarget[i]
			l.byUnit[i] = existing
			continue
		}
		seen[keys[i]], l.byUnit[i] = r, r
		r.forTarget = forTarget[i]
		l.rules = append(l.rules, r)
	}
	for _, i := range l.graph.Roots {
		root := l.byUnit[i]
		if root == nil {
			continue
		}
		root.public = true
		for _, kind := range root.unit.Target.CrateTypes {
			if (kind == "cdylib" || kind == "staticlib") && root.kind != crateRules[kind] {
				other := *root
				other.kind = crateRules[kind]
				l.rules = append(l.rules, &other)
			}
		}
	}
	return nil
}

// crateRules has the rules for types of crates.
var crateRules = map[string]string{
	"bin":        "rust_binary",
	"cdylib":     "rust_shared_library",
	"dylib":      "rust_library",
	"lib":        "rust_library",
	"proc-macro": "rust_proc_macro",
	"rlib":       "rust_library",
	"staticlib":  "rust_static_library",
}

func (l *lowerer) newRule(u *unit) (*rule, error) {
	pkg := l.packages[u.PackageID]
	if pkg == nil {
		return nil, failure.New(unsupportedCargoPackage, "cargo metadata has no package %s", u.PackageID)
	}
	dir, err := filepath.Rel(l.opts.SourceRoot, filepath.Dir(pkg.ManifestPath))
	if err != nil || dir == ".." || strings.HasPrefix(dir, "../") {
		return nil, failure.New(unsupportedCargoPackage, "%s is in %s, which is not part of the sources", pkg.Name, filepath.Dir(pkg.ManifestPath))
	}
	r := &rule{unit: u, pkg: pkg, dir: filepath.ToSlash(dir)}
	deps := u.Dependencies
	if u.Mode == modeRunBuildScript {
		r.kind = "cargo_build_script"
		deps = nil
		for _, d := range u.Dependencies {
			if other := &l.graph.Units[d.Index]; other.Mode == modeRunBuildScript {
				r.scripts = append(r.scripts, d.Index)
			} else {
				r.compiles, deps = other, other.Dependencies
			}
		}
		if r.compiles == nil {
			return nil, failure.New(unsupportedCargoTarget, "nothing compiles the build script of %s", pkg.Name)
		}
	} else if u.Mode == modeTest {
		r.kind = "rust_test"
	} else {
		// A crate that others can use is preferred.
		for _, kind := range []string{"proc-macro", "lib", "rlib", "dylib", "bin", "cdylib", "staticlib"} {
			if slices.Contains(u.Target.CrateTypes, kind) {
				r.kind = crateRules[kind]
				break
			}
		}
		if r.kind == "" {
			return nil, failure.New(unsupportedCargoTarget, "%s has types %v", u.Target.Name, u.Target.CrateTypes)
		}
	}
	for _, d := range deps {
		switch other := &l.graph.Units[d.Index]; {
		case other.Mode == modeRunBuildScript:
			r.scripts = append(r.scripts, d.Index)
		case u.Mode == modeTest && slices.Contains(other.Target.Kind, "bin"):
			r.programs = append(r.programs, d.Index)
		case slices.Contains(other.Target.Kind, "proc-macro"):
			r.macros = append(r.macros, d)
		default:
			r.crateDeps = append(r.crateDeps, d)
		}
	}
	return r, nil
}

func isBuildScript(u *unit) bool {
	return slices.Contains(u.Target.Kind, "custom-build")
}

// key identifies what a unit does, regardless of its profile.
func (l *lowerer) key(u *unit, keys []string) string {
	parts := []string{u.PackageID, u.Mode, strings.Join(u.Target.Kind, ","), u.Target.Name, strings.Join(u.Features, ",")}
	for _, d := range u.Dependencies {
		other := keys[d.Index]
		if other == "" {
			// The program of a build script.
			other = l.key(&l.graph.Units[d.Index], keys)
		}
		// Digests keep these from growing exponentially.
		parts = append(parts, d.ExternCrateName, digest(other))
	}
	return strings.Join(parts, "\x00")
}

// topological returns the units, ordered such that dependencies come first.
func (l *lowerer) topological() []int {
	var order []int
	seen := make([]bool, len(l.graph.Units))
	var visit func(i int)
	visit = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		for _, d := range l.graph.Units[i].Dependencies {
			visit(d.Index)
		}
		order = append(order, i)
	}
	for _, i := range slices.Concat(l.graph.Roots, l.graph.tests) {
		visit(i)
	}
	return order
}

// unitsForTarget returns the units that are not just part of tools.
func (l *lowerer) unitsForTarget() map[int]bool {
	result := map[int]bool{}
	var visit func(i int)
	visit = func(i int) {
		u := &l.graph.Units[i]
		if result[i] || slices.Contains(u.Target.Kind, "proc-macro") || isBuildScript(u) && u.Mode == modeBuild {
			return
		}
		result[i] = true
		for _, d := range u.Dependencies {
			visit(d.Index)
		}
	}
	for _, i := range slices.Concat(l.graph.Roots, l.graph.tests) {
		visit(i)
	}
	return result
}

// assignNames names targets after what they are called in Cargo. Libraries
// have the name of their package, unless a program is called the same.
func (l *lowerer) assignNames() {
	taken := map[string]bool{}
	rank := func(r *rule) int {
		switch {
		case r.kind == "rust_test":
			return 3
		case r.kind == "rust_binary":
			return 0
		case r.forTarget:
			return 1
		}
		return 2
	}
	for want := range 4 {
		for _, r := range l.rules {
			if rank(r) != want {
				continue
			}
			candidates := []string{r.pkg.Name, r.pkg.Name + "_lib"}
			switch {
			case r.kind == "rust_binary":
				candidates = []string{r.unit.Target.Name}
			case r.kind == "rust_test":
				candidates = l.testNames(r)
			case r.kind == "cargo_build_script":
				candidates = []string{r.pkg.Name + "_build_script"}
			case r.kind == "rust_shared_library":
				candidates = append(candidates, r.pkg.Name+"_shared")
			case r.kind == "rust_static_library":
				candidates = append(candidates, r.pkg.Name+"_static")
			}
			if want == 2 {
				// With the features that only tools need.
				candidates = append(candidates, candidates[0]+"_for_tools")
			}
			base := candidates[len(candidates)-1]
			for i := '2'; ; i++ {
				free := slices.IndexFunc(candidates, func(name string) bool { return !taken[r.dir+":"+name] })
				if free >= 0 {
					r.name = candidates[free]
					break
				}
				candidates = append(candidates, base+"_"+string(i))
			}
			taken[r.dir+":"+r.name] = true
		}
	}
}

// label returns how a rule refers to another one.
func (l *lowerer) label(from, to *rule) string {
	if from.dir == to.dir {
		return ":" + to.name
	}
	return l.absoluteLabel(to)
}

func (l *lowerer) absoluteLabel(to *rule) string {
	dir := path.Join(l.opts.PackagePath, to.dir)
	if dir == "." {
		dir = ""
	}
	return "//" + dir + ":" + to.name
}

// attributes are those of a rule. Ones without a value get left out.
type attributes struct{ spec *ir.NativeRuleSpec }

func (a attributes) str(name, value string) {
	if value != "" {
		a.spec.Attrs = append(a.spec.Attrs, ir.NativeAttr{Name: name, Str: value})
	}
}

func (a attributes) list(name string, values []string) {
	if len(values) > 0 {
		a.spec.Attrs = append(a.spec.Attrs, ir.NativeAttr{Name: name, List: sliceutil.SortedUnique(values)})
	}
}

func (a attributes) dict(name string, values map[string]string) {
	if len(values) > 0 {
		a.spec.Attrs = append(a.spec.Attrs, ir.NativeAttr{Name: name, Dict: values})
	}
}

func (l *lowerer) target(r *rule) ir.Target {
	source := r.unit
	if r.compiles != nil {
		source = r.compiles
	}
	root, _ := filepath.Rel(filepath.Dir(r.pkg.ManifestPath), source.Target.SrcPath)
	spec := &ir.NativeRuleSpec{Kind: r.kind, LoadFrom: rustRules}
	attrs := attributes{spec}
	str, list, dict := attrs.str, attrs.list, attrs.dict

	aliases := map[string]string{}
	labels := func(dependencies []dependency) []string {
		var result []string
		for _, d := range dependencies {
			other := l.byUnit[d.Index]
			label := l.label(r, other)
			if crate := crateName(other.unit.Target.Name); d.ExternCrateName != crate {
				aliases[label] = d.ExternCrateName
			}
			result = append(result, label)
		}
		return result
	}
	deps, macros := labels(r.crateDeps), labels(r.macros)
	nested := l.nestedPackages(r.dir)
	var flags []string
	if r.pkg.Source != "" {
		// As Cargo does for dependencies, which may deny warnings.
		flags = append(flags, "--cap-lints=allow")
	}

	if r.tested == nil {
		str("crate_root", filepath.ToSlash(root))
		str("edition", source.Target.Edition)
		str("version", r.pkg.Version)
	}
	list("crate_features", r.unit.Features)
	list("proc_macro_deps", macros)
	dict("aliases", aliases)
	if r.tested == nil {
		spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: "srcs", Glob: &ir.NativeGlob{
			Include: []string{"**/*.rs"}, Exclude: append([]string{"target/**"}, nested...)}})
	}
	files := &ir.NativeGlob{
		Include:    []string{"**"},
		Exclude:    append([]string{"**/* *", "**/*.rs", "BUILD.bazel", "target/**"}, nested...),
		AllowEmpty: true,
	}
	environment := l.environment(r)
	if r.kind == "rust_test" {
		l.addTestAttributes(r, attrs, files, environment)
	}
	switch {
	case r.kind == "cargo_build_script":
		spec.LoadFrom = cargoRules
		// These may read any file of the package, including its code.
		files.Exclude = append([]string{"**/* *", "BUILD.bazel", "target/**"}, nested...)
		spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: "data", Glob: files, List: l.filesElsewhere(r)})
		str("links", r.pkg.Links)
		str("pkg_name", r.pkg.Name)
		list("deps", deps)
		list("link_deps", l.linkDeps(r))
	case r.tested != nil:
		// This has the rest.
		list("deps", deps)
	default:
		spec.Attrs = append(spec.Attrs, ir.NativeAttr{Name: "compile_data", Glob: files, List: l.filesElsewhere(r)})
		for _, script := range r.scripts {
			deps = append(deps, l.label(r, l.byUnit[script]))
		}
		list("deps", deps)
		if crate := crateName(r.unit.Target.Name); crate != crateName(r.name) {
			str("crate_name", crate)
		}
		if r.unit.Profile.Panic == "abort" && r.kind != "rust_library" && r.kind != "rust_proc_macro" {
			flags = append(flags, "-Cpanic=abort")
		}
	}
	list("rustc_flags", flags)
	dict("rustc_env", environment)
	if r.kind == "cargo_build_script" {
		// These can read variables while they run as well.
		dict("build_script_env", environment)
	}
	visibility := "//visibility:public"
	if !r.public && r.kind != "rust_test" {
		visibility = "//" + l.opts.PackagePath + ":__subpackages__"
	}
	if r.kind != "rust_test" {
		list("visibility", []string{visibility})
	}
	return ir.Target{Name: r.name, Kind: ir.KindNativeRule, NativeRule: spec}
}

// linkDeps returns the libraries whose build scripts pass information on to
// that of another package. Those are ones for which Cargo.toml has links.
func (l *lowerer) linkDeps(r *rule) []string {
	var result []string
	for _, script := range r.scripts {
		for _, other := range l.rules {
			if other.kind == "rust_library" && slices.ContainsFunc(other.scripts, func(i int) bool { return l.byUnit[i] == l.byUnit[script] }) {
				result = append(result, l.label(r, other))
			}
		}
	}
	return result
}

// environment returns the variables that Cargo sets, except for the ones that
// the rules set themselves: the version, and the directory.
func (l *lowerer) environment(r *rule) map[string]string {
	result := map[string]string{}
	for name, value := range map[string]string{
		"CARGO_PKG_AUTHORS":      strings.Join(r.pkg.Authors, ":"),
		"CARGO_PKG_DESCRIPTION":  strings.TrimSpace(r.pkg.Description),
		"CARGO_PKG_HOMEPAGE":     r.pkg.Homepage,
		"CARGO_PKG_LICENSE":      r.pkg.License,
		"CARGO_PKG_REPOSITORY":   r.pkg.Repository,
		"CARGO_PKG_RUST_VERSION": r.pkg.RustVersion,
	} {
		// Of most libraries, nothing refers to these.
		if value != "" && (r.public || l.mentions(r, name)) {
			result[name] = strings.ReplaceAll(value, "$", "$$")
		}
	}
	if r.kind != "cargo_build_script" && r.name != r.pkg.Name {
		result["CARGO_PKG_NAME"] = r.pkg.Name
	}
	if r.kind == "rust_binary" {
		result["CARGO_BIN_NAME"] = r.unit.Target.Name
	}
	return result
}

// mentions returns whether the crate's root directory has code that refers to
// an environment variable.
func (l *lowerer) mentions(r *rule, variable string) bool {
	found := false
	_ = filepath.WalkDir(filepath.Dir(r.unit.Target.SrcPath), func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(p) != ".rs" {
			return nil
		}
		if body, err := os.ReadFile(p); err == nil && strings.Contains(string(body), variable) {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

var parentPath = regexp.MustCompile(`"((?:\.\./)+[^"*{}$\n]*)"`)

// filesElsewhere returns labels for files that the code of a crate refers to,
// but which are not in the crate's own directory. These are relative to either
// that directory, for build scripts, or the file that includes them. Only
// crates of the project itself have these, as others get packaged separately.
func (l *lowerer) filesElsewhere(r *rule) []string {
	if r.pkg.Source != "" || r.dir == "." {
		return nil
	}
	source := r.unit
	if r.compiles != nil {
		source = r.compiles
	}
	labels := map[string]bool{}
	_ = filepath.WalkDir(filepath.Dir(source.Target.SrcPath), func(p string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(p) != ".rs" {
			return nil
		}
		body, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		for _, match := range parentPath.FindAllSubmatch(body, -1) {
			base := filepath.Dir(p)
			if r.compiles != nil {
				base = filepath.Dir(r.pkg.ManifestPath)
			}
			rel, err := filepath.Rel(l.opts.SourceRoot, filepath.Join(base, string(match[1])))
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel+"/", r.dir+"/") {
				continue
			}
			if info, err := os.Stat(filepath.Join(l.opts.SourceRoot, rel)); err == nil {
				labels[l.share(filepath.ToSlash(rel), info.IsDir())] = true
			}
		}
		return nil
	})
	return slices.Sorted(maps.Keys(labels))
}

// share provides a file, or everything in a directory, to other packages.
func (l *lowerer) share(name string, directory bool) string {
	owner := "."
	for _, r := range l.rules {
		if r.dir != "." && strings.HasPrefix(name+"/", r.dir+"/") && len(r.dir) > len(owner) {
			owner = r.dir
		}
	}
	rel := strings.TrimPrefix(name, owner+"/")
	files := sharedFiles{dir: owner, name: strings.ReplaceAll(rel, "/", "_") + "_files", include: []string{rel}}
	if directory {
		files.include = []string{rel + "/**"}
		if rel == owner {
			files.include = []string{"**"}
		}
	}
	label := l.absoluteLabel(&rule{dir: owner, name: files.name})
	l.shared[label] = files
	return label
}

// nestedPackages returns patterns for the directories below a package that
// have other ones, but don't get a BUILD file as the build doesn't use them.
// Directories that solely contain such packages are listed as a whole.
func (l *lowerer) nestedPackages(dir string) []string {
	root := filepath.Join(l.opts.SourceRoot, dir)
	var result []string
	var visit func(rel string) bool
	// visit returns whether a directory has anything besides packages.
	visit = func(rel string) bool {
		entries, _ := os.ReadDir(filepath.Join(root, rel))
		if rel != "" && slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == "Cargo.toml" }) {
			return false
		}
		own := len(entries) == 0
		var others []string
		for _, entry := range entries {
			child := path.Join(rel, entry.Name())
			switch {
			case !entry.IsDir():
				own = true
			case rel == "" && (entry.Name() == "target" || entry.Name() == ".git"):
			case visit(child):
				own = true
			default:
				others = append(others, child+"/**")
			}
		}
		if own || rel == "" {
			result = append(result, others...)
			return true
		}
		return false
	}
	visit("")
	slices.Sort(result)
	return result
}

func crateName(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}
