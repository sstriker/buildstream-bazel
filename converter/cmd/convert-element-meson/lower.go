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
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/cclang"
	"github.com/sstriker/buildstream-bazel/internal/manifest"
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
	pkg := &ir.Package{
		Name:       intro.ProjectInfo.Name,
		SourceRoot: opts.SourceRoot,
	}

	// Map target ID → in-project Bazel label so the depends list
	// resolves. meson IDs follow `<name>@<sfx>` where sfx is sta/
	// sha/exe/cus etc.; we key the map by both ID and name to be
	// permissive (some meson versions have inconsistencies).
	targetByID := map[string]string{}
	targetByName := map[string]string{}
	// Map archive / shared-library output basename
	// (e.g. "libhello.a", "libfoo.so") to the same label, used
	// when a target's linker entry references the dep by output
	// path rather than by name (`link_with:` propagates as a
	// `libfoo.a` linker arg, NOT a `depends:` entry).
	targetByArchive := map[string]string{}
	for _, t := range intro.Targets {
		if t.Name == "" {
			continue
		}
		// Mirror meson's name preservation; Bazel labels accept
		// the same character set meson uses for target names
		// (alphanumerics, _, -, +) so no remapping required for
		// the FDSDK shape.
		label := ":" + t.Name
		targetByID[t.ID] = label
		targetByName[t.Name] = label
		for _, fn := range t.Filename {
			targetByArchive[filepath.Base(fn)] = label
		}
	}

	// Files that custom targets write, by path relative to the build
	// directory. Bazel refers to these by name, like to any other file.
	opts.customOutputs = map[string][]string{}
	needed := map[string]bool{}
	for _, t := range intro.Targets {
		if t.Type == "custom" {
			outs, err := relativizeOutputs(t.Filename, opts.BuildDir)
			if err != nil {
				continue
			}
			opts.customOutputs[t.ID] = outs
			opts.customOutputs[t.Name] = outs
		}
		for _, d := range t.Depends {
			needed[d] = true
		}
	}
	finder := &headerFinder{
		opts:       opts,
		generated:  sliceSet(slices.Concat(slices.Collect(maps.Values(opts.customOutputs))...)),
		configured: map[string]ir.Target{},
		includes:   map[string][]string{},
	}
	installed := finder.installedHeaders(intro.InstallPlan)

	// Index dependencies by name for ad-hoc lookup. meson's
	// intro-dependencies.json is the authoritative resolved list;
	// we use it to attach compile/link args verbatim when an
	// external dep isn't bound via the imports manifest but is
	// known to the build (e.g., `threads`/`pthread`).
	depByName := map[string]*Dependency{}
	for i := range intro.Dependencies {
		d := &intro.Dependencies[i]
		depByName[d.Name] = d
	}

	for _, t := range intro.Targets {
		if t.Subproject != nil && *t.Subproject != "" {
			return nil, newFailure(unsupportedMesonSubproject,
				"target %q lives in subproject %q (meson subprojects are not supported in v1)",
				t.Name, *t.Subproject)
		}
		switch t.Type {
		case "static library", "shared library", "both libraries":
			tgt, err := lowerLibrary(t, targetByID, targetByName, targetByArchive, depByName, opts)
			if err != nil {
				return nil, err
			}
			finder.addHeaders(&tgt, t, installed)
			pkg.Targets = append(pkg.Targets, tgt)
		case "executable":
			tgt, err := lowerExecutable(t, targetByID, targetByName, targetByArchive, depByName, opts)
			if err != nil {
				return nil, err
			}
			finder.addHeaders(&tgt, t, nil)
			pkg.Targets = append(pkg.Targets, tgt)
		case "custom":
			if t.BuildByDefault != nil && !*t.BuildByDefault && !t.Installed && !needed[t.ID] && !needed[t.Name] {
				// Only built on request, such as documentation.
				continue
			}
			tgt, err := lowerCustom(t, opts)
			if err != nil {
				return nil, err
			}
			pkg.Targets = append(pkg.Targets, tgt)
		case "run":
			// `run_target` is a developer convenience (meson's
			// version of `add_custom_target(... CONFIGURE_OUTPUT)`).
			// Skip rather than refuse — no consumer-visible
			// artifact, no Bazel analog needed.
			continue
		case "jar":
			return nil, newFailure(unsupportedMesonTargetType,
				"target %q has type %q (java rules not modeled in v1)", t.Name, t.Type)
		default:
			return nil, newFailure(unsupportedMesonTargetType,
				"target %q has unknown type %q", t.Name, t.Type)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(finder.configured)) {
		pkg.Targets = append(pkg.Targets, finder.configured[rel])
	}
	return pkg, nil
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
			fillLinkInfo(out, src, byArchive, opts)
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
		if out.LinkLanguage == "" {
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
	for _, p := range params {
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
// Toolchain-injected flags are dropped; everything else passes
// through to LinkOpts.
func fillLinkInfo(out *ir.Target, src TargetSource, byArchive map[string]string, opts LowerOptions) {
	for _, p := range src.Parameters {
		if isMesonInjectedLinkFlag(p) {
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
		out.LinkOpts = append(out.LinkOpts, p)
	}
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
	return strings.HasPrefix(p, "-Wl,-soname,") || strings.HasPrefix(p, "-flto")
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
