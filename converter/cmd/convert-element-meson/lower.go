// Lowering meson introspection into the IR consumed by
// converter/emit/bazel.
//
// Per-target translation:
//
//   - `static library`  → cc_library (linkstatic=true)
//   - `shared library`  → cc_library
//   - `both libraries`  → cc_library (Bazel toolchain decides static/shared)
//   - `executable`      → cc_binary
//   - `custom`          → genrule (best-effort lift; refuses on opaque shapes)
//   - `run`             → silently skipped (developer-convenience target;
//     no consumer-visible artifact, no Bazel analog).
//   - `jar`             → typed Tier-1 refusal (JVM toolchain not modeled).
//
// Per-target_sources:
//
//   - parameters split into Includes (`-I<dir>`), LocalDefines (`-D…`), Copts (rest).
//   - Includes pointing at the build dir are dropped, unless sources use
//     headers from there. See headers.go.
//   - Sources are projected from absolute → source-root-relative.
//
// Per-target dependencies:
//
//   - `depends` (in-project target IDs) become `:<name>` deps.
//   - `dependencies` (external) resolve via the imports manifest if
//     supplied, by name or by the libraries to link; otherwise produce a typed `unresolved-meson-dependency`
//     refusal.
package main

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/failure"
	"github.com/sstriker/buildstream-bazel/converter/internal/linkflags"
	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/cclang"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// LowerOptions tunes the lowering pass.
type LowerOptions struct {
	// SourceRoot is the absolute path of the meson source tree.
	// Sources outside this prefix surface as a refusal.
	SourceRoot string

	// BuildDir is the absolute path meson configured against. Used
	// to filter out build-dir-rooted include paths from the per-
	// target parameters list.
	BuildDir string

	// Imports, when non-nil, resolves cross-element external
	// dependencies (`dependency('foo')`) onto Bazel labels.
	Imports *manifest.Resolver

	// FallbackInstallTarget is the Bazel label of the
	// pipeline_install target whose install-root TreeArtifact the
	// target-fallback's pick_file stubs project files out of
	// (":<elem>_trace_build", the same-package install target). The
	// caller derives it from --bazel-package-path; empty yields the
	// ":_trace_build" default.
	FallbackInstallTarget string

	// customOutputs has the files that custom targets write, relative
	// to the build directory, by the ID and name of the target.
	customOutputs map[string][]string
}

// Lower translates the introspection bundle into an ir.Package
// ready for converter/emit/bazel.Emit. Returns a typed
// failure (Tier-1 code) on unsupported shapes, or a generic error
// on internal mismatches.
func Lower(intro *Introspect, opts LowerOptions) (*ir.Package, error) {
	pkg, _, err := LowerWithReport(intro, opts)
	return pkg, err
}

// Refusal is a custom target that the package lacks. No library or program
// needs it.
type Refusal struct {
	Target  string `json:"target"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// lowerer has what lowering a target needs to know about others.
type lowerer struct {
	intro  *Introspect
	opts   LowerOptions
	finder *headerFinder
	build  *buildFile

	// Labels by ID, name, and the basename of the output of each target. IDs
	// follow `<name>@<sfx>`. Some versions of meson refer to names instead.
	// The linker's arguments have outputs: `link_with:` propagates as
	// `libfoo.a`, NOT as a `depends:` entry.
	byID, byName, byArchive map[string]string
	// meson's intro-dependencies.json is the authoritative resolved list. It
	// has the arguments for dependencies that aren't bound via the imports
	// manifest, but are known to the build (e.g., `threads`/`pthread`).
	dependencies map[string]*Dependency
	installed    []string

	// Names of rules, and files that custom targets write.
	taken, files map[string]bool
}

// Report is what consumers of the package may want to know about it.
type Report struct {
	// Refused are the targets that got left out.
	Refused []Refusal `json:"refused"`

	// Tests are the ones that got left out.
	Tests []Refusal `json:"refused_tests"`
	// NotInstalled has the rules for programs that Meson doesn't install, if it installs
	// anything.
	NotInstalled []string `json:"not_installed"`

	// Bundle describes the bundle, if one was asked for.
	Bundle *Bundle `json:"bundle,omitempty"`

	// libraries has the rules for libraries that get installed, by the name
	// that -l takes.
	libraries map[string]string
}

// LowerWithReport is like Lower, but also returns a report.
func LowerWithReport(intro *Introspect, opts LowerOptions) (*ir.Package, *Report, error) {
	pkg := &ir.Package{
		Name:       intro.ProjectInfo.Name,
		SourceRoot: opts.SourceRoot,
	}
	opts.customOutputs = map[string][]string{}
	for _, t := range intro.Targets {
		if t.Type == "custom" || t.Type == "compile" {
			// Files that custom targets write, by path relative to the
			// build directory. Bazel refers to these by name, like to any
			// other file.
			if outs, err := relativizeOutputs(t.Filename, opts.BuildDir); err == nil {
				opts.customOutputs[t.ID] = outs
				opts.customOutputs[t.Name] = outs
			}
		}
	}
	l := &lowerer{
		taken: map[string]bool{},
		files: sliceSet(slices.Concat(slices.Collect(maps.Values(opts.customOutputs))...)),
		intro: intro, opts: opts,
		byID: map[string]string{}, byName: map[string]string{}, byArchive: map[string]string{},
		dependencies: map[string]*Dependency{},
	}
	for i := range intro.Dependencies {
		l.dependencies[intro.Dependencies[i].Name] = &intro.Dependencies[i]
	}
	var err error
	if l.build, err = loadBuildFile(opts); err != nil {
		return nil, nil, err
	}
	l.finder = &headerFinder{
		opts:       opts,
		generated:  sliceSet(slices.Concat(slices.Collect(maps.Values(opts.customOutputs))...)),
		configured: map[string]ir.Target{},
		includes:   map[string][]string{},
	}
	l.installed = l.finder.installedHeaders(intro.InstallPlan)
	if l.build != nil {
		l.build.finder = l.finder
	}
	targets := l.nameTargets(intro.Targets)
	for _, t := range targets {
		l.index(t)
	}

	var refused refusedTargets
	for _, t := range targets {
		if t.duplicate {
			continue
		}
		lowered, err := l.lower(t.Target)
		var refusal *failure.Error
		if errors.As(err, &refusal) && l.build != nil && (t.Type == "custom" || isRust(t.Target)) {
			refused.add(t.Name, refusal, opts.customOutputs[t.ID])
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		pkg.Targets = append(pkg.Targets, lowered...)
	}
	if pkg.Targets, err = refused.leaveOut(pkg.Targets); err != nil {
		return nil, nil, err
	}
	for _, rel := range slices.Sorted(maps.Keys(l.finder.configured)) {
		pkg.Targets = append(pkg.Targets, l.finder.configured[rel])
	}
	if l.build != nil {
		for _, name := range slices.Sorted(maps.Keys(l.build.groups)) {
			pkg.Targets = append(pkg.Targets, ir.Target{
				Name:       name,
				Kind:       ir.KindFilegroup,
				Srcs:       l.build.groups[name],
				Visibility: []string{"//visibility:private"},
			})
		}
	}
	report := &Report{Refused: refused.list, libraries: installedLibraries(targets)}
	l.addTests(pkg, targets, report)
	return pkg, report, nil
}

func installedLibraries(targets []namedTarget) map[string]string {
	libraries := map[string]string{}
	for _, t := range targets {
		if !t.Installed || len(t.Filename) == 0 || t.duplicate || !strings.HasSuffix(t.Type, "library") {
			continue
		}
		if match := libraryFile.FindStringSubmatch(filepath.Base(t.Filename[0])); match != nil {
			libraries[match[1]] = t.Name
		}
	}
	return libraries
}

var libraryFile = regexp.MustCompile(`^lib(.+?)\.(?:a|so(?:\.[0-9.]+)?)$`)

// refusedTargets are custom targets that can't be converted, and those in Rust.
type refusedTargets struct {
	list     []Refusal
	byOutput map[string]*failure.Error
	byLabel  map[string]*failure.Error
}

func (r *refusedTargets) add(name string, reason *failure.Error, outputs []string) {
	r.list = append(r.list, Refusal{Target: name, Code: string(reason.Code), Message: reason.Message})
	if r.byOutput == nil {
		r.byOutput = map[string]*failure.Error{}
		r.byLabel = map[string]*failure.Error{}
	}
	r.byLabel[":"+name] = reason
	for _, out := range outputs {
		r.byOutput[out] = reason
	}
}

// leaveOut removes the commands that read what refused targets would write, as
// these can't run either, and what links with refused libraries. It returns the
// reason of the refusal if a library or program needs any of the files.
func (r *refusedTargets) leaveOut(targets []ir.Target) ([]ir.Target, error) {
	for {
		var kept []ir.Target
		for _, t := range targets {
			reason := r.reasonFor(t)
			if reason != nil && t.Kind != ir.KindGenrule && !r.usesLabel(t) {
				return nil, reason
			}
			if reason != nil {
				r.add(t.Name, reason, t.GenruleOuts)
			} else {
				kept = append(kept, t)
			}
		}
		if len(kept) == len(targets) {
			return kept, nil
		}
		targets = kept
	}
}

func (r *refusedTargets) reasonFor(t ir.Target) *failure.Error {
	for _, file := range slices.Concat(t.Srcs, t.Hdrs, t.TextualHdrs) {
		if reason, ok := r.byOutput[file]; ok {
			return reason
		}
	}
	for _, label := range slices.Concat(t.Deps, t.GenruleTools) {
		if reason, ok := r.byLabel[label]; ok {
			return reason
		}
	}
	return nil
}

func (r *refusedTargets) usesLabel(t ir.Target) bool {
	return slices.ContainsFunc(t.Deps, func(label string) bool { return r.byLabel[label] != nil })
}

// packagePath returns the path in the package of a file in either tree, given
// its absolute path.
func packagePath(path string, opts LowerOptions) string {
	if opts.BuildDir != "" && filepath.IsAbs(path) && isUnderDir(path, opts.BuildDir) {
		if rel, err := filepath.Rel(opts.BuildDir, path); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return projectInclude(path, opts.SourceRoot)
}

func isRust(t Target) bool {
	return slices.ContainsFunc(t.TargetSources, func(src TargetSource) bool { return src.Language == "rust" })
}

// namedTarget is a target, whose name is unique.
type namedTarget struct {
	Target
	// original is the name that meson has for it.
	original string
	// duplicate is set for the static one of `both_libraries()`, or of two
	// with the same sources: a cc_library provides either.
	duplicate bool
}

// uniqueName returns the name of the rule for a target, which is the target's
// if possible.
func (l *lowerer) uniqueName(t Target) string {
	candidates := []string{t.Name}
	if len(t.Filename) > 0 {
		candidates = append(candidates, filepath.Base(t.Filename[0]))
		if outs, err := relativizeOutputs(t.Filename[:1], l.opts.BuildDir); err == nil {
			candidates = append(candidates, outs[0], "generate_"+outs[0])
		}
	}
	candidates = append(candidates, t.ID)
	for _, name := range candidates {
		name = ruleName(name)
		// Rules and files share a namespace. Bazel only warns about
		// commands that have the name of their single output.
		own := l.build == nil && t.Type == "custom" && slices.Equal(l.opts.customOutputs[t.ID], []string{name})
		if !l.taken[name] && (own || !l.files[name]) {
			l.taken[name] = true
			return name
		}
	}
	return ruleName(t.ID)
}

// nameTargets gives targets the names that they have in the package. Names in
// Meson are unique per directory and type only.
func (l *lowerer) nameTargets(targets []Target) []namedTarget {
	shared := map[string]Target{}
	for _, t := range targets {
		if t.Type == "shared library" {
			shared[t.DefinedIn+"\x00"+t.Name] = t
		}
	}
	// The project itself takes precedence over its subprojects.
	targets = slices.Clone(targets)
	slices.SortStableFunc(targets, func(a, b Target) int {
		return cmp.Compare(subprojectDepth(a), subprojectDepth(b))
	})
	var result []namedTarget
	for _, t := range targets {
		if t.Name == "" {
			continue
		}
		named := namedTarget{Target: t, original: t.Name}
		if twin, ok := shared[t.DefinedIn+"\x00"+t.Name]; ok {
			named.duplicate = t.Type == "static library" && hasSourcesOf(twin, t)
		}
		if !named.duplicate && t.Type != "run" && t.Type != "alias" {
			named.Name = l.uniqueName(t)
		}
		result = append(result, named)
	}
	return result
}

// hasSourcesOf returns whether a library gets compiled from all sources of
// another. If not, it may consist of the other, by way of `link_whole`.
func hasSourcesOf(t, other Target) bool {
	sources := map[string]bool{}
	for _, src := range t.TargetSources {
		for _, path := range slices.Concat(src.Sources, src.GeneratedSources) {
			sources[path] = true
		}
	}
	for _, src := range other.TargetSources {
		for _, path := range slices.Concat(src.Sources, src.GeneratedSources) {
			if !sources[path] {
				return false
			}
		}
	}
	return true
}

func subprojectDepth(t Target) int {
	if t.Subproject == nil || *t.Subproject == "" {
		return 0
	}
	return 1
}

var notInRuleNames = regexp.MustCompile(`[^a-zA-Z0-9_.+-]+`)

// ruleName returns a valid name for a rule, given that of a target or file.
func ruleName(name string) string {
	return notInRuleNames.ReplaceAllString(name, "_")
}

func (l *lowerer) index(t namedTarget) {
	// Bazel labels accept the same character set meson uses for target
	// names (alphanumerics, _, -, +) so no remapping is required.
	label := ":" + t.Name
	l.byID[t.ID] = label
	if _, ok := l.byName[t.original]; !ok || t.Type != "executable" {
		l.byName[t.original] = label
	}
	outs, err := relativizeOutputs(t.Filename, l.opts.BuildDir)
	for i, fn := range t.Filename {
		l.byArchive[filepath.Base(fn)] = label
		if l.build == nil || err != nil || t.Type == "custom" || t.Type == "compile" {
			continue
		}
		if t.Type == "executable" {
			l.build.programs[outs[i]] = label
		} else {
			l.build.libraries[outs[i]] = label
		}
	}
}

// neededTargets returns the IDs of custom targets that libraries and programs
// use, also by way of others.
func neededTargets(targets []Target) map[string]bool {
	byName := map[string]Target{}
	byOutput := map[string]Target{}
	var queue []Target
	for _, t := range targets {
		byName[t.Name], byName[t.ID] = t, t
		for _, fn := range t.Filename {
			byOutput[fn] = t
		}
		if t.Type != "custom" {
			queue = append(queue, t)
		}
	}
	needed := map[string]bool{}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		var uses []Target
		for _, d := range t.Depends {
			uses = append(uses, byName[d])
		}
		for _, src := range t.TargetSources {
			for _, path := range slices.Concat(src.Sources, src.GeneratedSources) {
				uses = append(uses, byOutput[path])
			}
		}
		for _, used := range uses {
			if used.Type == "custom" && !needed[used.ID] {
				needed[used.ID] = true
				queue = append(queue, used)
			}
		}
	}
	return needed
}

// lower returns the rules for a target, or none if Bazel has no use for it.
func (l *lowerer) lower(t Target) ([]ir.Target, error) {
	if l.build == nil && t.Subproject != nil && *t.Subproject != "" {
		return nil, newFailure(unsupportedMesonSubproject,
			"target %q lives in subproject %q (meson subprojects need build.ninja)",
			t.Name, *t.Subproject)
	}
	switch t.Type {
	case "static library", "shared library", "both libraries":
		return l.lowerCompiled(t, lowerLibrary, l.installed)
	case "executable":
		return l.lowerCompiled(t, lowerExecutable, nil)
	case "shared module":
		return l.lowerCompiled(t, lowerModule, nil)
	case "custom":
		if l.build == nil && t.BuildByDefault != nil && !*t.BuildByDefault && !t.Installed && !neededTargets(l.intro.Targets)[t.ID] {
			// Only built on request, such as documentation.
			return nil, nil
		}
		if copied := l.build.copyOf(l.opts.customOutputs[t.ID]); copied != "" {
			// Bazel has one tree where Meson has two, so it's already there.
			return []ir.Target{{Name: t.Name, Kind: ir.KindFilegroup, Srcs: []string{copied}, Visibility: []string{"//visibility:public"}}}, nil
		}
		tgt, err := l.lowerCustom(t)
		return []ir.Target{tgt}, err
	case "compile":
		return l.lowerPreprocessed(t)
	case "run", "alias":
		// `run_target` is a developer convenience (meson's
		// version of `add_custom_target(... CONFIGURE_OUTPUT)`), and
		// `alias_target` a group of others.
		// Skip rather than refuse — no consumer-visible
		// artifact, no Bazel analog needed.
		return nil, nil
	case "jar":
		return nil, newFailure(unsupportedMesonTargetType,
			"target %q has type %q (java rules not modeled in v1)", t.Name, t.Type)
	default:
		return nil, newFailure(unsupportedMesonTargetType,
			"target %q has unknown type %q", t.Name, t.Type)
	}
}

type lowerFunc func(Target, map[string]string, map[string]string, map[string]string, map[string]*Dependency, LowerOptions) (ir.Target, error)

// lowerCompiled returns the rule for a library or program, preceded by those
// for sources that a generator() writes for it.
func (l *lowerer) lowerCompiled(t Target, lower lowerFunc, installed []string) ([]ir.Target, error) {
	if isRust(t) {
		return nil, newFailure(unsupportedMesonTargetType, "target %q is written in Rust", t.Name)
	}
	result, generated, err := l.lowerGenerators(&t)
	if err != nil {
		return nil, err
	}
	for i := range t.TargetSources {
		l.useConfigured(&t.TargetSources[i])
	}
	tgt, err := lower(t, l.byID, l.byName, l.byArchive, l.dependencies, l.opts)
	if err != nil {
		return nil, err
	}
	l.finder.addHeaders(&tgt, t, installed)
	l.finder.addHeadersOfInputs(&tgt, t, generated)
	if tgt.Kind == ir.KindCCBinary && len(tgt.TextualHdrs) > 0 {
		name := t.Name + "_included_sources"
		result = append(result, includedSources(&tgt, l.uniqueName(Target{Name: name, ID: name})))
	}
	return append(result, tgt), nil
}

// useConfigured treats sources that configure_file() wrote like generated ones.
func (l *lowerer) useConfigured(src *TargetSource) {
	var sources []string
	src.GeneratedSources = slices.Clone(src.GeneratedSources)
	for _, path := range src.Sources {
		if l.opts.BuildDir != "" && isUnderDir(path, l.opts.BuildDir) {
			if rel, ok := l.finder.locate(path); ok {
				l.opts.customOutputs["configured_"+rel] = []string{rel}
				src.GeneratedSources = append(src.GeneratedSources, path)
				continue
			}
		}
		sources = append(sources, path)
	}
	src.Sources = sources
}

// lowerGenerators returns rules for the sources of a target that a generator()
// writes, and all commands that write sources of it. The rules' outputs become
// known like those of custom targets.
func (l *lowerer) lowerGenerators(t *Target) (rules []ir.Target, generated []*ninja.Build, err error) {
	if l.build == nil {
		return nil, nil, nil
	}
	seen := map[*ninja.Build]bool{}
	for _, src := range slices.Concat(t.TargetSources, l.generatedObjects(t)) {
		for _, path := range src.GeneratedSources {
			outs, err := relativizeOutputs([]string{path}, l.opts.BuildDir)
			if err != nil {
				return nil, nil, err
			}
			build := l.build.byOutput[outs[0]]
			if build == nil || seen[build] {
				continue
			}
			seen[build] = true
			generated = append(generated, build)
			if l.opts.isCustomOutput(outs[0]) {
				continue
			}
			outs = slices.Clone(build.Outputs)
			for i := range outs {
				outs[i] = filepath.ToSlash(filepath.Clean(outs[i]))
				l.finder.generated[outs[i]] = true
			}
			rule, err := l.build.lowerCommand(l.uniqueName(Target{Name: "generate_" + outs[0], ID: "generate_" + outs[0]}), outs)
			if err != nil {
				return nil, nil, newFailure(unsupportedMesonGeneratedSources, "target %q uses %s: %v", t.Name, outs[0], err)
			}
			assembly := slices.DeleteFunc(slices.Clone(rule.Srcs), func(src string) bool { return filepath.Ext(src) != ".asm" })
			if len(assembly) > 0 {
				found := l.finder.find(assembly, l.build.parameters(outs[0]))
				rule.Srcs = sliceutil.SortedUnique(slices.Concat(rule.Srcs, found.headers, found.textual))
			}
			rules = append(rules, rule)
			l.opts.customOutputs[rule.Name] = outs
			t.Depends = append(slices.Clone(t.Depends), rule.Name)
		}
	}
	return rules, generated, nil
}

// generatedObjects returns the objects that a generator() writes, such as those
// of NASM. Introspection doesn't have these.
func (l *lowerer) generatedObjects(t *Target) []TargetSource {
	outs, err := relativizeOutputs(t.Filename, l.opts.BuildDir)
	if err != nil || t.Type == "custom" {
		return nil
	}
	var result TargetSource
	for _, out := range outs {
		link := l.build.byOutput[out]
		if link == nil {
			continue
		}
		for _, input := range link.Inputs {
			build := l.build.byOutput[filepath.Clean(input)]
			if build == nil || !strings.HasPrefix(build.Rule, "CUSTOM_COMMAND") || !slices.Contains([]string{".o", ".obj"}, filepath.Ext(input)) {
				continue
			}
			result.GeneratedSources = append(result.GeneratedSources, filepath.Join(l.opts.BuildDir, input))
		}
	}
	if len(result.GeneratedSources) == 0 {
		return nil
	}
	t.objects = result.GeneratedSources
	return []TargetSource{result}
}

// lowerPreprocessed returns a rule for each file that `compiler.preprocess()`
// writes.
func (l *lowerer) lowerPreprocessed(t Target) ([]ir.Target, error) {
	if l.build == nil {
		return nil, newFailure(unsupportedMesonTargetType, "target %q has type %q, which needs build.ninja", t.Name, t.Type)
	}
	var result []ir.Target
	for _, out := range l.opts.customOutputs[t.ID] {
		name := "generate_" + out
		tgt, err := l.build.lowerCommand(l.uniqueName(Target{Name: name, ID: name}), []string{out})
		if err != nil {
			return nil, newFailure(unsupportedMesonCustomTarget, "preprocessor output %q: %v", out, err)
		}
		found := l.finder.find(tgt.Srcs, l.build.parameters(out))
		tgt.Srcs = sliceutil.SortedUnique(slices.Concat(tgt.Srcs, found.headers, found.textual))
		result = append(result, tgt)
	}
	return result, nil
}

// lowerCustom prefers a plain command. If the target needs more, such as
// variables or files that only the build file mentions, its command runs in a
// copy of the directories that it expects.
func (l *lowerer) lowerCustom(t Target) (ir.Target, error) {
	tgt, err := lowerCustom(t, l.opts)
	if l.build == nil || err == nil && l.build.suffices(t, tgt) {
		return tgt, err
	}
	outs := l.opts.customOutputs[t.ID]
	if len(outs) == 0 {
		return tgt, err
	}
	tgt, err = l.build.lowerCommand(t.Name, outs)
	if err != nil {
		return tgt, newFailure(unsupportedMesonCustomTarget, "custom target %q: %v", t.Name, err)
	}
	return tgt, nil
}

func sliceSet(items []string) map[string]bool {
	set := map[string]bool{}
	for _, item := range items {
		set[item] = true
	}
	return set
}

func (o LowerOptions) isCustomOutput(rel string) bool {
	for _, outs := range o.customOutputs {
		if slices.Contains(outs, rel) {
			return true
		}
	}
	return false
}

// lowerLibrary handles static / shared / both libraries.
func lowerLibrary(t Target, byID, byName, byArchiveBasename map[string]string, deps map[string]*Dependency, opts LowerOptions) (ir.Target, error) {
	out := ir.Target{
		Name:       t.Name,
		Kind:       ir.KindCCLibrary,
		Linkstatic: t.Type == "static library",
	}
	if len(t.Filename) > 0 {
		out.ArtifactName = filepath.Base(t.Filename[0])
	}
	if t.Installed && len(t.InstallFilename) > 0 {
		out.InstallDest = filepath.Dir(t.InstallFilename[0])
	}
	if err := fillSourcesAndFlags(&out, t, byArchiveBasename, opts); err != nil {
		return ir.Target{}, err
	}
	if err := fillDeps(&out, t, byID, byName, deps, opts); err != nil {
		return ir.Target{}, err
	}
	out.Visibility = []string{"//visibility:public"}
	return out, nil
}

// lowerExecutable handles type=executable.
func lowerExecutable(t Target, byID, byName, byArchiveBasename map[string]string, deps map[string]*Dependency, opts LowerOptions) (ir.Target, error) {
	out := ir.Target{
		Name: t.Name,
		Kind: ir.KindCCBinary,
	}
	if len(t.Filename) > 0 {
		out.ArtifactName = filepath.Base(t.Filename[0])
	}
	if err := fillSourcesAndFlags(&out, t, byArchiveBasename, opts); err != nil {
		return ir.Target{}, err
	}
	if err := fillDeps(&out, t, byID, byName, deps, opts); err != nil {
		return ir.Target{}, err
	}
	out.Visibility = []string{"//visibility:public"}
	return out, nil
}

// lowerModule handles type=shared module, which programs load at run time.
func lowerModule(t Target, byID, byName, byArchiveBasename map[string]string, deps map[string]*Dependency, opts LowerOptions) (ir.Target, error) {
	out, err := lowerLibrary(t, byID, byName, byArchiveBasename, deps, opts)
	// Nothing refers to its symbols when linking.
	out.Alwayslink = true
	return out, err
}

// lowerCustom handles type=custom (custom_target). Always
// returns either a non-nil ir.Target (lift succeeded) or a
// typed unsupported-meson-custom-target failure.
//
// Liftable shape: single target_sources entry, single-argv
// command with at most one input and at least one output, no
// @-substitutions other than the standalone @INPUT@ / @OUTPUT@
// tokens. Anything else refuses with a typed Tier-1 failure
// — there's no silent-skip path; refused targets surface to
// the operator via failure.json.
//
// What the lift does NOT detect (out of scope for v1):
//   - whether the command performs host probing (e.g. invoking
//     `uname` / `gcc --version` / `pkg-config`). meson's
//     introspect output is opaque about runtime behaviour, so
//     we can't reliably tell a "deterministic codegen tool"
//     apart from a "host probe" by inspecting argv. We accept
//     that the lifted genrule may bake host state into its
//     output if the user wired one; the failure mode is the
//     same as the equivalent kind:cmake execute_process
//     classifier's `probe` bucket — operators flag it manually
//     when they audit the rendered BUILD output.
//   - cross-machine custom_targets (the `machine: build` case
//     for cc-shaped target_sources is detected; custom_target
//     doesn't carry the same field shape).
func lowerCustom(t Target, opts LowerOptions) (ir.Target, error) {
	if len(t.TargetSources) == 0 {
		return ir.Target{}, newFailure(unsupportedMesonCustomTarget,
			"custom target %q has no target_sources", t.Name)
	}
	if len(t.TargetSources) != 1 {
		// meson's custom_target() emits multiple target_sources
		// entries when COMMAND chains span groups (multi-step
		// shell pipelines, mixed-language inputs, etc.) — a
		// shape v1 doesn't model. Refusing here keeps us from
		// silently dropping the second-and-later entries' inputs/
		// commands and rendering a genrule that doesn't match
		// the meson target's actual recipe.
		return ir.Target{}, newFailure(unsupportedMesonCustomTarget,
			"custom target %q has %d target_sources entries (multi-group / multi-COMMAND custom targets aren't lifted in v1)",
			t.Name, len(t.TargetSources))
	}
	src := t.TargetSources[0]
	if len(src.Compiler) == 0 {
		return ir.Target{}, newFailure(unsupportedMesonCustomTarget,
			"custom target %q has empty command", t.Name)
	}
	for _, arg := range src.Compiler {
		if strings.Contains(arg, "@CURRENT_SOURCE_DIR@") ||
			strings.Contains(arg, "@CURRENT_BUILD_DIR@") ||
			strings.Contains(arg, "@PRIVATE_DIR@") ||
			strings.Contains(arg, "@SOURCE_ROOT@") ||
			strings.Contains(arg, "@BUILD_ROOT@") ||
			strings.Contains(arg, "@DEPFILE@") ||
			strings.Contains(arg, "@OUTDIR@") {
			return ir.Target{}, newFailure(unsupportedMesonCustomTarget,
				"custom target %q uses unsupported substitution in command: %q",
				t.Name, arg)
		}
	}

	srcs, err := relativizeSources(src.Sources, opts.SourceRoot)
	if err != nil {
		return ir.Target{}, err
	}
	outs, err := relativizeOutputs(t.Filename, opts.BuildDir)
	if err != nil {
		return ir.Target{}, fmt.Errorf("custom target %q: %w", t.Name, err)
	}
	if len(outs) == 0 {
		return ir.Target{}, newFailure(unsupportedMesonCustomTarget,
			"custom target %q produces no outputs", t.Name)
	}

	argv, scripts := projectScripts(src.Compiler, opts.SourceRoot)
	cmd, err := renderCustomCmd(argv, srcs, outs)
	if err != nil {
		return ir.Target{}, fmt.Errorf("custom target %q: %w", t.Name, err)
	}
	for _, script := range scripts {
		srcs = appendUnique(srcs, script)
	}
	name := t.Name
	if slices.Contains(outs, name) {
		// Rules and files share a namespace.
		name = "generate_" + name
	}
	return ir.Target{
		Name:        name,
		Kind:        ir.KindGenrule,
		Srcs:        srcs,
		GenruleOuts: outs,
		GenruleCmd:  cmd,
		Visibility:  []string{"//visibility:public"},
		Tags:        []string{"meson-codegen-custom-target"},
	}, nil
}

// projectScripts replaces arguments that are files of the project with
// references to those, and returns them. Interpreters are looked up in PATH,
// instead of where they were at the time of conversion.
func projectScripts(argv []string, sourceRoot string) (replaced, scripts []string) {
	for i, arg := range argv {
		if filepath.IsAbs(arg) && sourceRoot != "" {
			if rel := projectInclude(arg, sourceRoot); rel != "" && rel != "." {
				scripts = append(scripts, rel)
				arg = scriptToken + rel
			} else if i == 0 {
				arg = filepath.Base(arg)
			}
		}
		replaced = append(replaced, arg)
	}
	return replaced, scripts
}

// scriptToken marks arguments that projectScripts replaced.
const scriptToken = "\x00"

var customTokenRE = regexp.MustCompile(`@(INPUT|OUTPUT)(\d*)@`)

// renderCustomCmd substitutes meson's @INPUT@ / @OUTPUT@ tokens, and
// those with an index, for $(location) of the files.
//
// Refusal rules:
//   - Any other argv element containing `@INPUT` or `@OUTPUT`, or an
//     index that is out of range.
//   - `@INPUT@` or `@OUTPUT@` within a larger argument, like
//     `--in=@INPUT@`, requires exactly one file.
//   - The argv must mention an input (when srcs is non-empty) and an
//     output (always), so the rendered genrule cmd actually references
//     its declared inputs/outputs. Otherwise Bazel would build a genrule
//     whose cmd ignores its srcs/outs — silently broken at action time.
func renderCustomCmd(argv, srcs, outs []string) (string, error) {
	out := make([]string, 0, len(argv))
	saw := map[string]bool{}
	for _, arg := range argv {
		if script, ok := strings.CutPrefix(arg, scriptToken); ok {
			out = append(out, "$(location "+script+")")
			continue
		}
		var rendered strings.Builder
		rest := arg
		for rest != "" || arg == "" {
			m := customTokenRE.FindStringSubmatchIndex(rest)
			literal := rest
			if m != nil {
				literal = rest[:m[0]]
			}
			if strings.Contains(literal, "@INPUT") || strings.Contains(literal, "@OUTPUT") {
				return "", newFailure(unsupportedMesonCustomTarget,
					"command argv contains unsupported meson substitution: %q", arg)
			}
			if literal != "" || arg == "" {
				rendered.WriteString(shellQuote(literal))
			}
			if m == nil {
				break
			}
			kind, index := rest[m[2]:m[3]], rest[m[4]:m[5]]
			files := srcs
			if kind == "OUTPUT" {
				files = outs
			}
			switch {
			case index != "":
				i, err := strconv.Atoi(index)
				if err != nil || i >= len(files) {
					return "", newFailure(unsupportedMesonCustomTarget,
						"%s used but %d file(s)", rest[m[0]:m[1]], len(files))
				}
				files = files[i : i+1]
			case len(files) == 0 || len(files) > 1 && rest[m[0]:m[1]] != arg:
				return "", newFailure(unsupportedMesonCustomTarget,
					"@%s@ used in %q but %d file(s)", kind, arg, len(files))
			}
			for i, file := range files {
				if i > 0 {
					rendered.WriteByte(' ')
				}
				rendered.WriteString("$(location " + file + ")")
			}
			saw[kind] = true
			rest = rest[m[1]:]
		}
		out = append(out, rendered.String())
	}
	if len(srcs) > 0 && !saw["INPUT"] {
		return "", newFailure(unsupportedMesonCustomTarget,
			"command argv has %d source(s) but doesn't reference @INPUT@; rendered genrule would ignore its declared inputs",
			len(srcs))
	}
	if !saw["OUTPUT"] {
		return "", newFailure(unsupportedMesonCustomTarget,
			"command argv doesn't reference @OUTPUT@; rendered genrule would ignore its declared outputs")
	}
	return strings.Join(out, " "), nil
}

// shellQuote wraps an argv element in single quotes for safe
// embedding into the genrule's cmd (Bazel runs the cmd under
// `/bin/sh -c`). The genrule cmd's $(location ...) substitutions
// are emitted unquoted by renderCustomCmd; everything else flows
// through this helper, which:
//
//   - Returns plain alphanumeric / `_` / `-` / `.` / `/` / `=`
//     args verbatim (the common shape — file paths, simple
//     identifiers, `--flag=value`). Keeps the rendered genrule
//     readable in the BUILD output.
//   - Single-quotes everything else, escaping embedded single
//     quotes via the canonical POSIX sequence: close the open
//     single-quote, emit a backslash-escaped single-quote, then
//     reopen the single-quote. The implementation expresses this
//     via strings.ReplaceAll(s, "'", "'"+`\`+"'"+"'") (or, more
//     readably, the Go raw-string form a few lines below this
//     comment) — followed by an outer "'"+ ... +"'" wrap that
//     the function itself adds. Covers the full POSIX shell
//     metacharacter set (semicolon, pipe, ampersand, redirect,
//     parens, newline, dollar, backtick, backslash, glob chars,
//     whitespace) without enumerating each one — anything that
//     isn't in the safe set goes through quoting.
func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if !isShellSafeRune(r) {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}

func isShellSafeRune(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z':
		return true
	case r >= 'A' && r <= 'Z':
		return true
	case r >= '0' && r <= '9':
		return true
	}
	switch r {
	case '_', '-', '.', '/', '=', '+', ':', ',', '@', '%':
		return true
	}
	return false
}

// fillSourcesAndFlags walks target_sources, pulling the cc-shaped
// entry and projecting it onto the IR target's Srcs / Includes /
// Defines / Copts. Linker entries are forwarded to fillLinkInfo
// where they're decomposed into LinkOpts + in-project Deps.
func fillSourcesAndFlags(out *ir.Target, t Target, byArchive map[string]string, opts LowerOptions) error {
	objects, err := relativizeOutputs(t.objects, opts.BuildDir)
	if err != nil {
		return err
	}
	out.Srcs = append(out.Srcs, objects...)
	for _, src := range t.TargetSources {
		if src.IsLinker() {
			// `ar` / `gcc-ar` linker entries belong to static-
			// library archive steps; their `parameters` are
			// archiver flags (e.g. "csrD"), not linker flags.
			// Skip them — Bazel's cc_library handles archiving
			// internally.
			if isArchiverLinker(src.Linker) {
				continue
			}
			fillLinkInfo(out, t, src, byArchive, opts)
			continue
		}
		if !src.IsCompile() {
			continue
		}
		// We only model the host-machine compile group in v1.
		// build-machine entries (cross-builds) are rare in FDSDK
		// and need a different lowering strategy (separate
		// toolchain selection). Refuse.
		if src.Machine != "" && src.Machine != "host" {
			return newFailure(unsupportedMesonCrossCompile,
				"target %q has machine=%q (cross/build-machine compile groups not modeled)",
				t.Name, src.Machine)
		}
		srcs, err := relativizeSources(src.Sources, opts.SourceRoot)
		if err != nil {
			return fmt.Errorf("target %q: %w", t.Name, err)
		}
		out.Srcs = append(out.Srcs, srcs...)
		// Those that custom targets write are files of the package as
		// well. Others are of generator(), whose commands
		// introspection doesn't have.
		for _, p := range src.GeneratedSources {
			rel, err := relativizeOutputs([]string{p}, opts.BuildDir)
			if err != nil || !opts.isCustomOutput(rel[0]) {
				return newFailure(unsupportedMesonGeneratedSources,
					"target %q references generated source %q, which is not the output of a custom_target",
					t.Name, p)
			}
			out.Srcs = append(out.Srcs, rel[0])
		}
		applyCompileParameters(out, src.Parameters, opts)
		if out.LinkLanguage == "" || src.Language == "cpp" {
			out.LinkLanguage = src.Language
		}
	}
	return nil
}

// applyCompileParameters splits a compile argv into Includes (-I…),
// Defines (-D…), and Copts (everything else). meson injects build-
// dir-rooted includes (`-I<bd>/<name>.<sfx>.p`) that are useless to
// Bazel; those get filtered when opts.BuildDir is set.
func applyCompileParameters(out *ir.Target, params []string, opts LowerOptions) {
	for i, p := range params {
		if i > 0 && params[i-1] == "-include" {
			// The compiler searches it like any other header.
			if rel := packagePath(p, opts); rel != "" {
				out.Copts = append(out.Copts, rel)
				out.Includes = appendUnique(out.Includes, ".")
				continue
			}
		}
		switch {
		case strings.HasPrefix(p, "-I"):
			path := strings.TrimPrefix(p, "-I")
			if opts.BuildDir != "" && isUnderDir(path, opts.BuildDir) {
				// headerFinder adds those that have headers.
				continue
			}
			rel := projectInclude(path, opts.SourceRoot)
			if rel == "" {
				if label := opts.Imports.UmbrellaForIncludeDir(path); label != "" {
					out.Deps = appendUnique(out.Deps, label)
					continue
				}
				// External include (system / sysroot). Keep
				// as a Copt so the toolchain picks it up;
				// `includes` only accepts package-relative
				// paths.
				out.Copts = append(out.Copts, p)
				continue
			}
			if rel == "." {
				// Meson always adds the source root. Likewise,
				// headerFinder adds it if needed.
				continue
			}
			out.Includes = appendUnique(out.Includes, rel)
		case strings.HasPrefix(p, "-D"):
			out.LocalDefines = appendUnique(out.LocalDefines, strings.TrimPrefix(p, "-D"))
		case cclang.WarnsOfMissingIncludeDirs(p):
		case isToolchainHandledFlag(p):
			// Bazel's cc toolchain emits the canonical form of
			// these flags; preserving the meson copy would
			// duplicate them in every cc_* rule's copts. Drop.
			continue
		default:
			out.Copts = append(out.Copts, p)
		}
	}
}

// isToolchainHandledFlag returns true for flags Bazel's cc toolchain
// emits unconditionally (so meson's verbatim copy adds noise without
// changing semantics).
func isToolchainHandledFlag(p string) bool {
	switch p {
	case "-fPIC", "-fpic", "-fPIE", "-fpie",
		"-fdiagnostics-color=always",
		"-fdiagnostics-color=auto",
		"-fdiagnostics-color=never":
		return true
	}
	// Link-time optimization needs support of the entire toolchain.
	return strings.HasPrefix(p, "-flto")
}

// fillLinkInfo handles a non-archiver linker entry's parameters.
// Bare `lib<name>.a` / `lib<name>.so` references — meson's encoding
// of `link_with: <foo>` — resolve into Deps via the byArchive map.
// Toolchain-injected flags are dropped, and so are those for a
// shared library itself, as it becomes a cc_library; everything
// else passes through to LinkOpts.
func fillLinkInfo(out *ir.Target, t Target, src TargetSource, byArchive map[string]string, opts LowerOptions) {
	for _, p := range src.Parameters {
		if isMesonInjectedLinkFlag(p) || t.Type != "executable" && linkflags.IsSharedOnly(p) {
			continue
		}
		base := filepath.Base(p)
		if strings.HasSuffix(base, ".a") || strings.HasSuffix(base, ".so") || soVersionedSuffix(base) {
			if lab, ok := byArchive[base]; ok {
				out.Deps = appendUnique(out.Deps, lab)
				continue
			}
		}
		if ex := lookupLinkArg(opts.Imports, p); ex != nil {
			out.Deps = appendUnique(out.Deps, ex.BazelLabel)
			continue
		}
		if path, input := linkInput(p, opts); input != "" {
			p = path
			out.AdditionalLinkerInputs = appendUnique(out.AdditionalLinkerInputs, input)
		}
		out.LinkOpts = append(out.LinkOpts, p)
	}
}

// linkInput returns an argument of the linker that ends with the path of a file
// of the project, like that of a version script, with its location. It also
// returns the path in the package, which is empty for other arguments.
func linkInput(arg string, opts LowerOptions) (location, input string) {
	i := strings.LastIndexAny(arg, ",=") + 1
	input = packagePath(arg[i:], opts)
	if input == "" || input == "." || !strings.HasPrefix(arg, "-Wl,") {
		return arg, ""
	}
	return arg[:i] + "$(location " + input + ")", input
}

// lookupLinkArg returns the export of another element that provides the
// library that an argument of the linker refers to, by name or as a file.
func lookupLinkArg(imports *manifest.Resolver, arg string) *manifest.Export {
	if name, ok := strings.CutPrefix(arg, "-l"); ok {
		return imports.LookupLinkLibrary(name)
	}
	if strings.HasPrefix(arg, "-") {
		return nil
	}
	return imports.LookupArchiveBasename(arg)
}

// lookupLinkArgs returns the labels of all libraries among the arguments that a
// dependency adds, or ok=false if other elements don't provide all of them.
func lookupLinkArgs(imports *manifest.Resolver, args []string) (labels []string, ok bool) {
	for _, arg := range args {
		if ex := lookupLinkArg(imports, arg); ex != nil {
			labels = append(labels, ex.BazelLabel)
		} else if !strings.HasPrefix(arg, "-L") && !strings.HasPrefix(arg, "-Wl,") {
			return nil, false
		}
	}
	return labels, len(labels) > 0
}

func isArchiverLinker(linker []string) bool {
	if len(linker) == 0 {
		return false
	}
	bin := filepath.Base(linker[0])
	switch bin {
	case "ar", "gcc-ar", "llvm-ar", "lib":
		return true
	}
	return false
}

// soVersionedSuffix recognises shared-object basenames that carry a
// SONAME version (libfoo.so.1, libfoo.so.1.2.3). Returns true when
// the basename's `.so` is followed by a `.<digit>` chain.
func soVersionedSuffix(base string) bool {
	idx := strings.Index(base, ".so")
	if idx < 0 {
		return false
	}
	rest := base[idx+len(".so"):]
	if rest == "" {
		return false
	}
	if rest[0] != '.' {
		return false
	}
	for _, r := range rest[1:] {
		if !(r == '.' || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

func isMesonInjectedLinkFlag(p string) bool {
	switch p {
	case "-Wl,--as-needed",
		"-Wl,--no-undefined",
		"-Wl,--start-group",
		"-Wl,--end-group",
		"-shared",
		"-fPIC":
		return true
	}
	// Meson refers to its build directory with -rpath and -rpath-link.
	return strings.HasPrefix(p, "-Wl,-soname,") || strings.HasPrefix(p, "-Wl,-rpath") || strings.HasPrefix(p, "-flto")
}

// fillDeps walks the in-project `depends` list and the external
// `dependencies` list, populating out.Deps. Bare-archive references
// (`libfoo.a` / `libfoo.so` / SONAME-versioned shapes) in the
// linker entry's parameters are matched against in-project archive
// outputs by basename in fillLinkInfo. v1 doesn't yet parse `-l<name>`
// linker args; cross-element link resolution for system libraries is
// expected to flow through the `dependencies` field
// (intro-dependencies.json's `link_args`) rather than raw `-l`
// fragments. If a fixture exposes raw `-l` references that need
// imports-manifest recovery (mirroring kind:cmake's
// LookupLinkLibrary), wire it here.
func fillDeps(out *ir.Target, t Target, byID, byName map[string]string, deps map[string]*Dependency, opts LowerOptions) error {
	// In-project deps via `depends` (preferred — meson IDs are
	// authoritative) or by name when an ID isn't recognized.
	for _, d := range t.Depends {
		if _, ok := opts.customOutputs[d]; ok {
			// Targets have these as srcs and hdrs.
			continue
		}
		if lab, ok := byID[d]; ok {
			out.Deps = appendUnique(out.Deps, lab)
			continue
		}
		// meson sometimes puts plain target names here (older
		// versions, library-of-libraries patterns). Fall back to
		// the by-name index.
		if lab, ok := byName[d]; ok {
			out.Deps = appendUnique(out.Deps, lab)
			continue
		}
		return fmt.Errorf("target %q: depends entry %q not found in target list",
			t.Name, d)
	}

	// External deps via `dependencies` (names like `glib-2.0`).
	// Resolution order:
	//   1. imports manifest LookupCMakeTarget(name) — the cross-
	//      element bind; mirrors how kind:cmake wires deps
	//      through the orchestrator-emitted manifest.
	//   2. imports manifest LookupCMakeTarget(name + "::" + name)
	//      — the convention bind kind:cmake's writeCmakeImports-
	//      Manifest defaults to.
	//   3. imports manifest, by the libraries that the dependency
	//      adds to the link, or by its name for the result of
	//      find_library(), which isn't in the list of dependencies.
	//   4. imports manifest, by the module of pkg-config that it is.
	//   5. external dep is internally resolved by meson without
	//      a Bazel binding (e.g., `threads` -> `-pthread`); fold
	//      its compile_args / link_args into Copts / LinkOpts.
	//   6. otherwise refuse with unresolved-meson-dependency.
	for _, name := range t.Dependencies {
		if opts.Imports != nil {
			if ex := opts.Imports.LookupCMakeTarget(name); ex != nil {
				out.Deps = appendUnique(out.Deps, ex.BazelLabel)
				continue
			}
			if ex := opts.Imports.LookupCMakeTarget(name + "::" + name); ex != nil {
				out.Deps = appendUnique(out.Deps, ex.BazelLabel)
				continue
			}
		}
		d, known := deps[name]
		if known {
			if addImportedDependency(out, d, opts.Imports) {
				continue
			}
		} else if ex := opts.Imports.LookupLinkLibrary(name); ex != nil {
			out.Deps = appendUnique(out.Deps, ex.BazelLabel)
			continue
		}
		if known && (len(d.CompileArgs) > 0 || len(d.LinkArgs) > 0) {
			// "Built-in" dep we can fold inline. Most of these
			// carry pure flags (e.g., threads → -pthread) and
			// don't need a separate Bazel target.
			for _, a := range d.CompileArgs {
				out.Copts = appendUnique(out.Copts, a)
			}
			out.LinkOpts = append(out.LinkOpts, d.LinkArgs...)
			continue
		}
		if opts.BuildDir != "" {
			// Meson found it or can do without. It isn't of another
			// element, but something like find_library('m'). The
			// arguments that it adds are among those of the target.
			continue
		}
		return newFailure(unresolvedMesonDependency,
			"target %q: dependency %q not bound by imports manifest and not folded by meson",
			t.Name, name)
	}
	sort.Strings(out.Deps)
	return nil
}

// addImportedDependency has a target depend on the elements that provide an
// external dependency, or returns false if other elements don't.
func addImportedDependency(out *ir.Target, d *Dependency, imports *manifest.Resolver) bool {
	labels, ok := lookupLinkArgs(imports, d.LinkArgs)
	element := imports.LookupPkgConfig(d.Name)
	known := element != nil && element.UmbrellaLabel != ""
	if !ok && !known {
		return false
	}
	if known {
		// This may only have headers. Flags to compile with are among
		// those of the target.
		out.Deps = appendUnique(out.Deps, element.UmbrellaLabel)
	}
	if !ok {
		// It needs libraries of the toolchain in addition.
		for _, arg := range d.LinkArgs {
			if ex := lookupLinkArg(imports, arg); ex != nil {
				labels = append(labels, ex.BazelLabel)
			} else if !strings.HasPrefix(arg, "-L") {
				out.LinkOpts = appendUnique(out.LinkOpts, arg)
			}
		}
	}
	for _, label := range labels {
		out.Deps = appendUnique(out.Deps, label)
	}
	// Bazel passes the include directories of deps.
	out.Copts = slices.DeleteFunc(out.Copts, func(flag string) bool {
		return strings.HasPrefix(flag, "-I") && slices.Contains(d.CompileArgs, flag)
	})
	return true
}

// projectInclude maps an absolute include path to a source-root-relative
// directory, or "" if path is outside the source root. Returns the
// path with forward-slash separators so Bazel's `includes = [...]`
// renders portably; the rest of the codebase follows the same
// convention (Bazel paths/labels are `/`-separated regardless of
// host OS).
func projectInclude(path, sourceRoot string) string {
	if sourceRoot == "" {
		return ""
	}
	if path == sourceRoot {
		return "."
	}
	if strings.HasPrefix(path, sourceRoot+string(filepath.Separator)) {
		return filepath.ToSlash(path[len(sourceRoot)+1:])
	}
	return ""
}

// relativizeOutputs projects a custom_target's `filename` paths
// (intro-targets.json reports them as build-dir-rooted absolute
// paths) onto build-dir-relative names suitable for a Bazel
// genrule's `outs`. Preserves any subdir component
// (e.g. `<build>/gen/out.h` → `gen/out.h`) so downstream rules
// reading the output find it at the same relative path the
// meson command writes to.
//
// Refuses on:
//   - duplicate basenames once relativized — Bazel's `outs`
//     attribute requires unique paths, and a name collision
//     usually signals the original meson target writes to
//     distinct subdirs that this v1 lift can't structurally
//     replicate.
//   - absolute paths that don't lie under buildDir. The
//     intro-targets schema is supposed to guarantee custom_target
//     outputs land inside the build tree; an out-of-tree absolute
//     path is anomalous (cross-project artifact, manually-set
//     output prefix), and silently falling back to the basename
//     would risk hiding a real misconfiguration. Surfacing it as
//     a typed Tier-1 refusal lets the operator audit before the
//     genrule renders something subtly wrong.
//
// Falls back to the basename when buildDir is empty — the live-
// cmake / live-meson path always populates it, but offline test
// fixtures and standalone-converter dev runs may not.
func relativizeOutputs(filenames []string, buildDir string) ([]string, error) {
	out := make([]string, 0, len(filenames))
	seen := map[string]struct{}{}
	for _, fn := range filenames {
		var rel string
		switch {
		case buildDir == "":
			rel = filepath.Base(fn)
		case filepath.IsAbs(fn) && isUnderDir(fn, buildDir):
			r, err := filepath.Rel(buildDir, fn)
			if err != nil {
				return nil, fmt.Errorf("relativize output %q: %w", fn, err)
			}
			rel = filepath.ToSlash(r)
		case !filepath.IsAbs(fn):
			// Already relative (rare but legal).
			rel = filepath.ToSlash(fn)
		default:
			return nil, newFailure(unsupportedMesonCustomTarget,
				"output path %q lies outside build dir %q — meson normally roots custom_target outputs at the build dir, so this likely indicates an unsupported manually-set output prefix",
				fn, buildDir)
		}
		if _, dup := seen[rel]; dup {
			return nil, newFailure(unsupportedMesonCustomTarget,
				"output basename collision after relativization: %q (filenames=%v) — Bazel genrule outs must be unique",
				rel, filenames)
		}
		seen[rel] = struct{}{}
		out = append(out, rel)
	}
	return out, nil
}

// relativizeSources projects each absolute path to source-root-
// relative. Sources outside the source tree (e.g. ones from a
// subproject) refuse. All returned paths use forward-slash
// separators so Bazel `srcs = [...]` renders portably — Bazel's
// label/path syntax is `/`-separated regardless of host OS, and
// the rest of the converter codebase follows the same convention.
func relativizeSources(srcs []string, sourceRoot string) ([]string, error) {
	out := make([]string, 0, len(srcs))
	for _, p := range srcs {
		if !filepath.IsAbs(p) {
			out = append(out, filepath.ToSlash(p))
			continue
		}
		if sourceRoot == "" {
			return nil, fmt.Errorf("absolute source path %q with no --source-root", p)
		}
		p = filepath.Clean(p)
		if p == sourceRoot {
			return nil, fmt.Errorf("source path equals source root: %q", p)
		}
		if !strings.HasPrefix(p, sourceRoot+string(filepath.Separator)) {
			return nil, newFailure(unsupportedMesonSubproject,
				"source path %q lies outside source root %q", p, sourceRoot)
		}
		out = append(out, filepath.ToSlash(p[len(sourceRoot)+1:]))
	}
	return out, nil
}

// isUnderDir reports whether path is dir itself or a descendant
// of dir. Plain `strings.HasPrefix(path, dir)` would match sibling
// paths (`/tmp/bd2/include` falsely matches `/tmp/bd`); the
// separator-anchored check rules them out. Both inputs are passed
// through filepath.Clean so trailing slashes / repeated separators
// don't sneak past the comparison.
func isUnderDir(path, dir string) bool {
	if dir == "" {
		return false
	}
	cp := filepath.Clean(path)
	cd := filepath.Clean(dir)
	if cp == cd {
		return true
	}
	return strings.HasPrefix(cp, cd+string(filepath.Separator))
}

func appendUnique(in []string, item string) []string {
	for _, e := range in {
		if e == item {
			return in
		}
	}
	return append(in, item)
}
