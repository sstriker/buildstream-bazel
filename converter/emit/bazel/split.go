package bazel

import (
	"bytes"
	"fmt"
	"hash/fnv"
	"maps"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/cclang"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// EmitSplit renders a lowered *ir.Package as one BUILD.bazel per
// directory (the "gazelle model"), mirroring the
// CMakeLists/add_subdirectory layout the converter recorded in
// pkg.SubPackages. It returns a map keyed by element-root-relative
// sub-package directory — "" for the root package, "src/util" for a
// sub-directory — whose values are the rendered BUILD.bazel bytes for
// that package.
//
// The transform is the heart of --split-packages. It partitions the
// package's targets by their declaring directory, synthesizes a header
// cc_library per include-root so cmake's single-`-I`-root include
// semantics survive the split, and rewrites every intra-element dep /
// source path to the cross-package label form. It then calls the
// EXISTING EmitWithOptions once per package group (no new IR tree type,
// no emit-internals fork) with a per-package BazelPackagePath so the
// `# gazelle:cc_search` directives frame correctly.
//
// SourceKey regime: when opts.SourceKey != "", srcs/hdrs are emitted as
// @src_<key>//: absolute labels by EmitWithOptions and are
// package-location-independent. The transform leaves those paths
// element-root-relative (it never re-relativizes them); only the local
// (SourceKey=="") regime trims paths to the sub-package.
//
// Install-derived & synthesized targets (filegroups, cc_import,
// cmake_config_bundle, aliases, genrules, interface libs, per-language
// sub-libraries) carry no SubPackages entry and stay in the root
// package; their cross-element labels keep the element-root form.
func EmitSplit(pkg *ir.Package, opts Options) (map[string][]byte, error) {
	local := opts.SourceKey == ""
	opts.linkKinds = linkKindsOf(pkg)

	// 1. Discover the package set and synthesize header libraries.
	//    headerLibs maps an include-root dir → the synthesized header
	//    cc_library's bare name; the package dir for that lib is the
	//    include-root dir itself.
	plan := planSplit(pkg, local)
	plan.setBase(strings.Trim(opts.BazelPackagePath, "/"))

	// Surface the include over-grant (the element-root header-lib forwarding
	// re-propagates nested include-roots' bare -I beyond cmake's element-root-
	// RELATIVE grant — the structural source of the compile-db include_mismatch).
	// Report-only diagnostic so the operator knows it's happening without a lens
	// run; the fix is the root_headers redesign (ROADMAP).
	if opts.Warn != nil {
		if og := plan.overGrantedIncludeRoots(); len(og) > 0 {
			shown := og
			const cap = 8
			suffix := ""
			if len(shown) > cap {
				shown = shown[:cap]
				suffix = fmt.Sprintf(" … (+%d more)", len(og)-cap)
			}
			fmt.Fprintf(opts.Warn,
				"emit: cmake-include-over-grant: %d nested include-root header lib(s) are re-exported via the element-root header-lib forwarding, so their bare -I propagates to every consumer of the element-root grant — cmake grants only element-root-RELATIVE reachability, so consumers may receive includes cmake scopes more narrowly. Quantify per-TU with SURVEY_COMPILE_DB (include_mismatch); fix tracked in ROADMAP (root_headers). Roots: %s%s\n",
				len(og), strings.Join(shown, ", "), suffix)
		}
	}

	// 2. Partition real targets by their declaring directory and
	//    rewrite each target's srcs / hdrs / deps for the split layout.
	groups := map[string][]ir.Target{} // dir → targets
	// exportsByDir collects per-package exports_files() needs raised by
	// cross-package source references in the local regime.
	exportsByDir := map[string]map[string]struct{}{}

	// Ensure every header-lib package and every declaring dir exists as
	// a key so empty packages still render (rare, but keeps the set
	// stable).
	ensure := func(dir string) {
		if _, ok := groups[dir]; !ok {
			groups[dir] = nil
		}
	}

	// Synthesized build-time glob() filegroups backing file(GLOB)-sourced
	// genrules, plus the labels to splice into each producing genrule's srcs.
	globFilegroups, globLabels := plan.globSrcFilegroups(pkg)

	// Per-producing-package generated-header wrapper libraries, plus the
	// wrapper labels to splice into each consumer's deps (a consumer that
	// #includes a tablegen .inc).
	genHdrWrappers, genHdrLabels, err := plan.generatedHeaderWrappers(pkg)
	if err != nil {
		return nil, err
	}
	genHdrWrapperDirs := plan.wrapperDirs(genHdrWrappers)
	inheritedIncludes := plan.inheritGeneratedHeaders(pkg, genHdrLabels, genHdrWrapperDirs)

	for _, t := range pkg.Targets {
		dir := plan.targetDirT(t)
		// Synthesized output-producing rules (genrule custom-command
		// recovery, write_file configure_file/file(GENERATE) bakes,
		// cmake_configure_file lifts) carry no SubPackages entry, so
		// targetDir defaults them to root. But a rule's output must
		// live in the rule's OWN Bazel package — a root rule whose
		// out is "include/llvm/Config/config.h" both collides with
		// the //include package's boundary ("output file conflicts
		// with another package") and is unreachable from a consumer
		// in //include that lists the file as a generated hdr
		// ("missing input file '//include:llvm/Config/config.h'").
		// Place the rule in the package that owns its (first / sole)
		// output so the out is package-local and a same-package
		// consumer resolves the bare-name srcs/hdrs reference (e.g.
		// eigen's compile_<snippet> cc_binaries off a configure_file
		// genrule; LLVM's per-package header libs off the config.h
		// write_file bakes). Only the local regime re-relativizes the
		// out (rewriteTarget below); the SourceKey regime keeps
		// element-root-relative paths.
		if local {
			if out := primaryGeneratedOutput(t); out != "" {
				if od := plan.deepestPkg(out); od != "" {
					dir = od
				}
			}
		}
		ensure(dir)
		// Drop file(GLOB)-covered srcs before rewriting: split serves them
		// via the synthesized glob() filegroup, so listing them explicitly
		// (relativized + exported) would be redundant. Guarded on the labels
		// actually existing, so the inputs are never silently lost.
		src := t
		if len(t.GlobSrcGroups) > 0 && len(globLabels[t.Name]) > 0 {
			src = dropGlobSrcFiles(t)
		}
		src.Includes = appendNewDirs(src.Includes, inheritedIncludes[t.Name])
		rt := rewriteTarget(src, dir, plan, local, exportsByDir)
		// Splice the synthesized file(GLOB) glob-filegroup labels into this
		// genrule's srcs (full labels, so no further rewriting), and drop
		// the now-consumed metadata.
		if labels := globLabels[t.Name]; len(labels) > 0 {
			rt.Srcs = append(append([]string(nil), rt.Srcs...), labels...)
			sort.Strings(rt.Srcs)
			rt.GlobSrcGroups = nil
		}
		// Splice the generated-header wrapper labels into this consumer's
		// deps (full cross-package labels, so no further rewriting). The
		// keep-marker pass tags them `# keep` so a gazelle maintenance pass
		// — which can't resolve the generated .inc to a target — preserves
		// the edge.
		addGeneratedHeaderDeps(&rt, src, genHdrLabels[t.Name], genHdrWrapperDirs)
		// A filegroup / pkg_files whose only srcs were bare packaged
		// directories (dropped above) would render as an empty, useless
		// rule — and pkg_files/filegroup both require a non-empty srcs
		// (the template renders `srcs = ,` for an empty list, which is
		// unparseable). Skip it. install(FILES)/install(DIRECTORY) of a
		// dir that became its own package is served by the
		// layout-independent install-root path.
		if (rt.Kind == ir.KindFilegroup || rt.Kind == ir.KindPkgFiles) &&
			len(rt.Srcs) == 0 && len(t.Srcs) > 0 {
			continue
		}
		groups[dir] = append(groups[dir], rt)
	}

	// Add the synthesized header libraries to their include-root
	// packages.
	for inc, name := range plan.headerLibs {
		ensure(inc)
		groups[inc] = append(groups[inc], plan.headerLibTarget(inc, name, local, exportsByDir))
	}

	// Add the per-package root-walk header libs + their aggregate. These are
	// populated only for the multi-package RootInclude shape (abseil's
	// element-root grant spanning many packages); the single-package shape
	// (glm) leaves them empty and restores the prefix on the target itself.
	for owner, name := range plan.rootHdrLibs {
		ensure(owner)
		groups[owner] = append(groups[owner], plan.rootHdrLibTarget(owner, name))
	}
	if plan.rootHdrAgg != "" {
		ensure("")
		groups[""] = append(groups[""], plan.rootHdrAggTarget())
	}

	// Add the synthesized file(GLOB) glob() filegroups to their owning
	// packages (referenced by the globbing genrules above).
	for d, fgs := range globFilegroups {
		ensure(d)
		groups[d] = append(groups[d], fgs...)
	}

	// Add the synthesized generated-header wrapper libraries to their
	// producing packages (depended on by the consumers spliced above).
	for d, ws := range genHdrWrappers {
		ensure(d)
		groups[d] = append(groups[d], ws...)
	}

	// A package that owes ONLY exports_files() — no targets of its own, e.g. a
	// root with just add_subdirectory() whose committed source (gen.py) feeds a
	// re-homed in-source-workdir genrule in a sub-package — still needs a
	// BUILD.bazel to host the exports_files() and mark the directory a package
	// (else the cross-package label //pkg:gen.py hits "no such package").
	for d := range exportsByDir {
		ensure(d)
	}

	// 3. Render each package group via the shared EmitWithOptions, CONCURRENTLY.
	// Each group is an independent BUILD file (its own EmitWithOptions ->
	// build.Format, the per-package CPU cost profiling flagged as the emit
	// hotspot), so a big multi-package project (eigen, LLVM, VTK) parallelizes
	// the formatting across cores. The output is byte-identical: each body is
	// deterministic for its package and keyed by dir, and a failure is reported
	// deterministically (the lexicographically-first failing dir) regardless of
	// goroutine scheduling. EmitWithOptions holds no shared mutable state.
	base := strings.Trim(opts.BazelPackagePath, "/")
	out := map[string][]byte{}
	errs := map[string]error{}
	workers := splitEmitWorkers
	if workers < 1 {
		workers = 1
	}
	sem := make(chan struct{}, workers)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for dir, targets := range groups {
		wg.Add(1)
		sem <- struct{}{}
		go func(dir string, targets []ir.Target) {
			defer wg.Done()
			defer func() { <-sem }()
			body, err := renderSplitPackage(pkg, targets, dir, opts, base, exportsByDir[dir])
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs[dir] = err
				return
			}
			out[dir] = body
		}(dir, targets)
	}
	wg.Wait()
	if len(errs) > 0 {
		failed := make([]string, 0, len(errs))
		for d := range errs {
			failed = append(failed, d)
		}
		sort.Strings(failed)
		return nil, errs[failed[0]]
	}
	return out, nil
}

// splitEmitWorkers bounds EmitSplit's per-package render concurrency. The
// per-package build.Format is CPU-bound, so this tracks the core count — with a
// deliberate floor of 2 so the concurrent path is always exercised (a 1-core CI
// runner still spawns 2 workers, never silently falling back to a serial loop).
// A benchmark or a caller that wants deterministic single-threaded rendering can
// lower it.
var splitEmitWorkers = max(runtime.NumCPU(), 2)

// renderSplitPackage renders one directory's BUILD body: the sub-package
// (targets + the propagated common-copts label; HeaderComments only at the
// root) through EmitWithOptions, plus any exports_files() the package owes
// cross-package source consumers. Pure — no shared state — so EmitSplit calls
// it concurrently across packages.
func renderSplitPackage(pkg *ir.Package, targets []ir.Target, dir string, opts Options, base string, exportsNeeds map[string]struct{}) ([]byte, error) {
	sub := &ir.Package{
		Name:       pkg.Name,
		SourceRoot: pkg.SourceRoot,
		Targets:    targets,
		// Propagate the common-copts constant label so each per-dir BUILD that
		// holds a PrependCommonCopts target emits the load() + `COMMON_COPTS +
		// [...]`. The label is absolute (//<root-pkg>:…), so every sub-package
		// references the one constant file.
		CommonCoptsLabel: pkg.CommonCoptsLabel,
	}
	// HeaderComments only on the root package.
	if dir == "" {
		sub.HeaderComments = pkg.HeaderComments
	}
	// Every sub-package renders arms from the same fold, so the
	// family map propagates whole (labels are globally unique).
	if len(pkg.SelectArmFamilies) > 0 {
		sub.SelectArmFamilies = pkg.SelectArmFamilies
	}
	subOpts := opts
	subOpts.BazelPackagePath = joinPkgPath(base, dir)
	body, err := EmitWithOptions(sub, subOpts)
	if err != nil {
		return nil, fmt.Errorf("split-packages: emit %q: %w", dirKey(dir), err)
	}
	// Append any exports_files() this package owes cross-package source
	// consumers.
	exportsNeeds = maps.Clone(exportsNeeds)
	for _, t := range targets {
		// A file that a program of the same name is, for example, which is
		// visible by itself.
		delete(exportsNeeds, t.Name)
	}
	if len(exportsNeeds) > 0 {
		body, err = appendExportsFiles(body, exportsNeeds)
		if err != nil {
			return nil, fmt.Errorf("split-packages: exports_files %q: %w", dirKey(dir), err)
		}
	}
	return body, nil
}

// primaryGeneratedOutput returns the element-root-relative output path
// EmitSplit uses to decide which package a synthesized output-producing
// rule belongs in: the first genrule out, the write_file out, or the
// cmake_configure_file out. Empty for non-producing kinds (real
// cc_library / cc_binary targets, whose package comes from SubPackages).
func primaryGeneratedOutput(t ir.Target) string {
	switch t.Kind {
	case ir.KindGenrule:
		if len(t.GenruleOuts) > 0 {
			return t.GenruleOuts[0]
		}
	case ir.KindWriteFile:
		return t.WriteFileOut
	case ir.KindCMakeConfigureFile:
		if t.CMakeConfigureFile != nil {
			return t.CMakeConfigureFile.Out
		}
	}
	return ""
}

// splitPlan is the precomputed split layout: per-target declaring dir,
// the synthesized header-library names per include-root, and the set of
// headers physically under each include-root.
type splitPlan struct {
	sub        map[string]string   // target name → declaring dir ("" = root)
	placed     map[string]string   // target name → landingDir (incl. synthesized producers homed by output path); see populate in planSplit
	headerLibs map[string]string   // include-root dir → header-lib name
	headersIn  map[string][]string // include-root dir → element-root-relative header paths under it
	base       string              // repo-root-relative element package path (label base)
	pkgs       []string            // every sub-package dir (incl. ""), longest-first

	// Root-walk (element-root include) header libraries. A target whose
	// include root is the ELEMENT ROOT (RootInclude — cmake's
	// target_include_directories(${PROJECT_SOURCE_DIR})) has the "" entry
	// dropped from Includes (Bazel rejects includes=[""]) and its headers
	// folded into Hdrs by the discoverHeaders walk. When those headers span a
	// SINGLE package, rewriteTarget restores the prefix with include_prefix on
	// the target itself (the glm path). When they span MULTIPLE packages under
	// split, include_prefix can't apply, so the element-root header surface is
	// re-homed into per-package header libs (each carrying its package's
	// headers with include_prefix=<pkg>) aggregated behind one lib that every
	// RootInclude target depends on. These maps drive that synthesis; they stay
	// empty (and the glm path stays in force) unless the root-walk set is
	// genuinely multi-package.
	rootHdrLibs map[string]string   // owning package dir → root-walk header-lib name
	rootHdrsIn  map[string][]string // owning package dir → element-root-relative header paths
	rootHdrAgg  string              // aggregate lib name in the root package ("" when no multi-package root walk)

	// genOuts is the set of element-root-relative paths that are GENERATED by
	// some rule in the package (a genrule out or a write_file out), as opposed
	// to on-disk source files. A cross-package reference to a generated file
	// resolves to the producing rule's output target directly, so it must NOT
	// also be raised in the owning package's exports_files() — Bazel errors
	// "source file X conflicts with existing generated file from rule …". Used
	// by headerLibTarget to suppress the exports_files() need for the OpenBLAS
	// codegen sources (driver/<n>/CMakeFiles/<routine>.c, written by write_file)
	// it rolls into the root include-root header lib.
	genOuts map[string]bool

	// genOutProducer maps a generated output path (genrule out / write_file out)
	// to the NAME of the rule that produces it, so a cross-package consumer of
	// that output can publicize the producer (see publicize).
	genOutProducer map[string]string

	// codegenToolRoots maps an in-element genrule TOOL target name to the set of
	// output-root dirs (first path component of the genrule's outs) that genrules
	// using it as a tool produce into. A codegen tool PRODUCES that root and must
	// not DEPEND on the root's include-root header lib (which holds the tool's own
	// generated outputs) — that's a dependency cycle. grpc: grpc_cpp_plugin is the
	// tool of the gens/ protoc genrules; cmake's global `-I<build>/gens` would
	// otherwise wire grpc_cpp_plugin → gens:gens_headers → reflection.pb.h → its
	// genrule → grpc_cpp_plugin. rewriteTarget consults this to drop that root's
	// header-lib dep from the tool. Same cycle class as the rootHdrLibTarget
	// genOuts exclusion.
	codegenToolRoots map[string]map[string]bool

	// publicize is the set of rule names whose visibility must be forced to
	// public because a generated output of theirs is referenced directly (in
	// srcs) by a consumer in a DIFFERENT package. A genrule's outputs inherit
	// the genrule's visibility, so a private producer (the converter's default
	// for standalone custom commands) makes its output unreachable from another
	// package — e.g. curl's `tool_hugehelp.c` genrule in //src consumes the
	// `docs/cmdline-opts/curl.txt` output of a genrule in the root package.
	// The generated-HEADER (.inc) path doesn't need this: it's consumed via a
	// same-package `generated_includes` wrapper (itself public), not by a direct
	// cross-package output reference.
	publicize map[string]bool
}

// deepestPkg returns the longest sub-package directory that owns path p
// (p equals it or sits under it). "" (the root package) owns everything
// not claimed by a deeper package, so it is always the fallback. Used to
// detect when a retained srcs/hdrs entry would cross into a deeper
// package — an illegal Bazel cross-boundary reference once that
// directory has its own BUILD.
func (p *splitPlan) deepestPkg(s string) string {
	for _, d := range p.pkgs {
		if _, ok := relUnder(d, s); ok {
			return d
		}
	}
	return ""
}

// targetDir returns the declaring directory of target name, "" (root)
// when unknown — install-derived / synthesized targets fall here.
func (p *splitPlan) targetDir(name string) string {
	if d, ok := p.sub[name]; ok {
		return d
	}
	return ""
}

// targetDirT is targetDir with the PER-TARGET placement override a recognized
// native rule carries (NativeRuleSpec.SubPackage). It's authoritative for those
// rules because the name-keyed p.sub can't distinguish two same-named rules in
// different packages (a/msg.proto + b/msg.proto → two //…:msg_proto). Falls back
// to the name-keyed dir for everything else.
func (p *splitPlan) targetDirT(t ir.Target) string {
	if t.NativeRule != nil && t.NativeRule.SubPackage != "" {
		return t.NativeRule.SubPackage
	}
	return p.targetDir(t.Name)
}

// landingDir returns the Bazel package dir a target is placed in by the emit
// loop: its declaring dir, overridden (local regime) to the package owning its
// primary generated output so the out is package-local. Mirrors the dir
// computation in EmitSplit's partition loop; used by the cross-package
// gen-output publicize pre-pass.
func (p *splitPlan) landingDir(t ir.Target, local bool) string {
	dir := p.targetDirT(t)
	if local {
		if out := primaryGeneratedOutput(t); out != "" {
			if od := p.deepestPkg(out); od != "" {
				dir = od
			}
		}
	}
	return dir
}

// headerLibTarget builds the synthesized header cc_library for an
// include-root dir. The lib lives in package `inc`; a header physically
// under a DEEPER package than `inc` can't be named by a package-relative
// string — that's an invalid label ("'…/sub' is a subpackage"). Three cases
// for such a deeper-package entry (local regime only — the SourceKey regime
// prefixes hdrs to package-location-independent @src_<key>//: labels, so no
// relabel):
//
//   - a GENERATED compiled source (a write_file/genrule .c/.S/... out, e.g.
//     OpenBLAS rolls every codegenned `driver/<n>/CMakeFiles/<routine>.c`
//     into the root include-root's header surface): DROP it. It's a compiled
//     translation unit its owning package already builds in a cc_library
//     srcs — never #included as a header — so it has no place in a header
//     lib's hdrs, and keeping it would only force the producing write_file
//     rule public (it's emitted private) to satisfy cross-package visibility.
//   - any other deeper-package SOURCE header (a real .h sibling): cross-
//     package file label + an exports_files() need in the owning package,
//     exactly like rewriteTarget does for a real target's cross-package hdrs.
//   - a generated *header* (.h/.inc out): cross-package label, but NO
//     exports_files() (a generated file is already a target; exports_files()
//     over it errors "source file conflicts with existing generated file").
func (p *splitPlan) headerLibTarget(inc, name string, local bool, exportsByDir map[string]map[string]struct{}) ir.Target {
	hdrs := make([]string, 0, len(p.headersIn[inc]))
	for _, h := range p.headersIn[inc] {
		if local {
			if dh := p.deepestPkg(h); dh != inc {
				// A generated compiled source owned by a deeper package is a
				// translation unit that package compiles itself — drop it from
				// the header aggregation rather than relabel+expose it.
				if p.genOuts[h] && cclang.IsCompiledSource(h) {
					continue
				}
				// Header owned by a deeper package: cross-package label (+
				// exports_files() for an on-disk source). A bare packaged dir
				// (file=="") isn't a file label, so it falls through to the
				// package-relative path below.
				if file, _ := relUnder(dh, h); file != "" {
					hdrs = append(hdrs, crossPkgLabel(p, dh, file))
					if !p.genOuts[h] {
						recordExportedFile(exportsByDir, dh, file)
					}
					continue
				}
			}
		}
		rel, _ := relUnder(inc, h)
		hdrs = append(hdrs, rel)
	}
	sort.Strings(hdrs)

	// Forward to descendant include-root header libs. cmake's include
	// dirs are additive and recursive: a target with `-I<inc>` can
	// `#include` any header physically under `<inc>`, spelled relative
	// to `<inc>`. Monolithic emit captures this because discoverHeaders
	// walks `<inc>` recursively, so every such header lands in one
	// target's hdrs. Under --split-packages each header is assigned to
	// its LONGEST-matching include-root (planSplit), so when include
	// roots nest — VTK's `vtk_module_third_party` forwarders declare
	// `ThirdParty/token`, `ThirdParty/token/vtktoken`, and (via the
	// internal lib's `includes=["."]`) `ThirdParty/token/vtktoken/token`
	// — the deepest root claims every header and the ancestor header
	// libs are left empty. A consumer that depended on the ancestor lib
	// (because it had `-IThirdParty/token` on its include path) would
	// then resolve no headers. Restore the recursive reachability by
	// depending on every strict-descendant include-root's header lib:
	// Bazel stages those libs' hdrs at their package-relative paths, and
	// this lib's own `includes=["."]` supplies the search root, so the
	// ancestor-prefixed `#include <vtktoken/token/Token.h>` resolves.
	// As a bonus this turns the otherwise-empty ancestor cc_library into
	// a non-empty one, clearing the empty-cc-library idiom finding.
	var deps []string
	for r2, n2 := range p.headerLibs {
		if r2 == inc {
			continue
		}
		if _, ok := relUnder(inc, r2); ok {
			deps = append(deps, crossPkgLabel(p, r2, n2))
		}
	}
	sort.Strings(deps)

	return ir.Target{
		Name:       name,
		Kind:       ir.KindCCLibrary,
		Hdrs:       hdrs,
		Includes:   []string{"."},
		Deps:       deps,
		Visibility: []string{"//visibility:public"},
	}
}

// rootHdrLibTarget builds the per-package root-walk header library for owner
// (splitPlan.rootHdrLibs). It carries owner's slice of the element-root header
// surface, re-relativized to the package and re-prefixed with
// include_prefix=<owner> so that cmake's `#include "<owner>/foo.h"` resolves
// again after --split-packages re-homed the file to a package-local path.
// owner=="" (the root package) needs no prefix — those headers already sit at
// their element-root-relative paths.
func (p *splitPlan) rootHdrLibTarget(owner, name string) ir.Target {
	hdrs := make([]string, 0, len(p.rootHdrsIn[owner]))
	for _, h := range p.rootHdrsIn[owner] {
		// Generated outputs are NOT part of the source element-root grant — they
		// belong to their producing genrule / generated-header wrapper. Pulling a
		// generated header into the root-walk aggregate cycles when its producer
		// depends back on the aggregate: grpc's element_root_headers → a generated
		// reflection.pb.h → its genrule → grpc_cpp_plugin → grpc_plugin_support →
		// (element-root grant) element_root_headers. abseil/glm's root-walk is all
		// SOURCE headers, so this exclusion is a no-op there.
		if p.genOuts[h] {
			continue
		}
		rel, _ := relUnder(owner, h)
		hdrs = append(hdrs, rel)
	}
	sort.Strings(hdrs)
	t := ir.Target{
		Name:       name,
		Kind:       ir.KindCCLibrary,
		Hdrs:       hdrs,
		Visibility: []string{"//visibility:public"},
	}
	if owner != "" {
		// A subpackage lib's hdrs were re-relativized to the package
		// (casts.h, not absl/base/casts.h), so restore the element-root path
		// with include_prefix=<owner> → `#include "absl/base/casts.h"` resolves.
		t.IncludePrefix = owner
	} else {
		// The root-package lib owns the headers in element-root dirs that are
		// NOT their own Bazel package (abseil's header-only absl/meta,
		// absl/utility, …). Those hdrs already sit at their element-root paths
		// (absl/meta/type_traits.h), so includes=["."] — which puts the element
		// root on the search path — is what makes `#include "absl/meta/..."`
		// resolve (include_prefix would wrongly double the absl/ prefix).
		t.Includes = []string{"."}
	}
	return t
}

// rootHdrAggTarget builds the aggregate root-walk header library: a headerless
// cc_library in the root package whose deps fan out to every per-package
// rootHdrLib, so a single dep on it re-exposes the whole element-root `#include`
// surface (each piece at its include_prefix-restored path). Every RootInclude
// target that triggered the multi-package split depends on this aggregate
// (rewriteTarget) — mirroring the `target_include_directories(${SOURCE_DIR})`
// grant, which lets such a target include any header under the root.
func (p *splitPlan) rootHdrAggTarget() ir.Target {
	deps := make([]string, 0, len(p.rootHdrLibs))
	for owner, name := range p.rootHdrLibs {
		deps = append(deps, crossPkgLabel(p, owner, name))
	}
	sort.Strings(deps)
	return ir.Target{
		Name:       p.rootHdrAgg,
		Kind:       ir.KindCCLibrary,
		Deps:       deps,
		Visibility: []string{"//visibility:public"},
	}
}

// overGrantedIncludeRoots returns the include-root dirs whose synthesized header
// lib (`includes=["."]`, propagating a bare `-I<dir>`) is re-exported by an
// ANCESTOR include-root's header lib via headerLibTarget's descendant-forwarding
// (the "Forward to descendant include-root header libs" block). cmake grants a
// `-I<element root>` target only element-root-RELATIVE reachability, NOT the
// bare `-I` of every nested include-root — so that forwarding (the element-root
// `root_headers` lib forwards every other include-root) over-grants those bare
// paths to every consumer of the ancestor. This is the structural source of the
// include over-propagation the compile-db lens measures (OpenBLAS
// `lapack-netlib/LAPACKE/include` etc.); see ROADMAP (root_headers). Sorted,
// deduped.
func (p *splitPlan) overGrantedIncludeRoots() []string {
	var out []string
	for r2 := range p.headerLibs {
		for inc := range p.headerLibs {
			if inc == r2 {
				continue
			}
			if _, ok := relUnder(inc, r2); ok {
				out = append(out, r2)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// globSrcFilegroups synthesizes the build-time glob() filegroups that back
// file(GLOB)-derived genrule sources. For each GlobSrcGroup{Dir, Pattern}
// on a genrule it locates Dir's owning package and emits — deduped per
// (package, name) — a filegroup(srcs = glob(["<rel>/<pattern>"])), then
// records the filegroup's label so EmitSplit can splice it into the
// genrule's srcs. Keeping the glob in project B (rather than the frozen
// convert-time match set) is what re-evaluates the genrule's deps when a
// matching file is added post-conversion.
//
// byDir maps owning-package dir → the filegroups to inject there;
// labelsFor maps genrule name → the filegroup labels to add to its srcs.
func (p *splitPlan) globSrcFilegroups(pkg *ir.Package) (byDir map[string][]ir.Target, labelsFor map[string][]string) {
	byDir = map[string][]ir.Target{}
	labelsFor = map[string][]string{}
	seen := map[string]bool{} // owningDir + "\x00" + name → already synthesized
	for _, t := range pkg.Targets {
		if t.Kind != ir.KindGenrule || len(t.GlobSrcGroups) == 0 {
			continue
		}
		var labels []string
		seenLabel := map[string]bool{}
		for _, g := range t.GlobSrcGroups {
			owningDir := p.deepestPkg(g.Dir)
			rel, _ := relUnder(owningDir, g.Dir)
			pattern := g.Pattern
			if rel != "" {
				pattern = rel + "/" + pattern
			}
			name := globSrcName(rel, g.Pattern)
			label := crossPkgLabel(p, owningDir, name)
			if !seenLabel[label] {
				seenLabel[label] = true
				labels = append(labels, label)
			}
			if key := owningDir + "\x00" + name; !seen[key] {
				seen[key] = true
				byDir[owningDir] = append(byDir[owningDir], ir.Target{
					Name:          name,
					Kind:          ir.KindFilegroup,
					FilegroupGlob: []string{pattern},
					Visibility:    []string{"//visibility:public"},
				})
			}
		}
		sort.Strings(labels)
		labelsFor[t.Name] = labels
	}
	return byDir, labelsFor
}

// generatedIncludesName is the name of the synthesized generated-header
// wrapper cc_library in each producing package. It deliberately does NOT end
// in "_headers" (nor "_srcs"): split's other synthesized rules use those
// suffixes — headerLibName(dir) is `<dir>_headers`, globSrcName is
// `..._srcs` — so a bare "generated_headers" would collide with the header
// lib of an include root literally named "generated". The "_includes" form
// sits outside every synthesized-name scheme; generatedHeaderWrappers still
// fails fast if a real project target claims it. The consumer-side per-item
// keep marker recognizes a dep on the wrapper by this label suffix.
const generatedIncludesName = "generated_includes"

// generatedIncludesTag marks the synthesized wrapper so addKeepMarkers can
// whole-rule-keep it by tag — robust against a user rule that happens to
// share generatedIncludesName in a non-producing package (which must NOT be
// kept), and against any future rename.
const generatedIncludesTag = "cmake-codegen-generated-includes"

// generatedHeaderWrappers synthesizes, per producing package, a
// generated-header wrapper cc_library (named generatedIncludesName) carrying
// that package's generated `.inc` headers in textual_hdrs (with
// includes=["."] supplying the genfiles include root), and returns the
// wrapper labels each consumer must depend on. Producer and consumer are
// usually distinct packages — a tablegen `.inc` is generated under //include
// but #included by a library in //llvm/lib/... — so the consumer can't reach
// the genrule output as a bare same-package input; it depends on the
// wrapper, whose textual_hdrs declare the output as an input and whose
// includes put the package root on the consumer's -I. byDir maps a
// producing-package dir → its wrapper; labelsFor maps a consumer name → the
// sorted wrapper labels it needs.
func (p *splitPlan) generatedHeaderWrappers(pkg *ir.Package) (byDir map[string][]ir.Target, labelsFor map[string][]string, err error) {
	byDir = map[string][]ir.Target{}
	labelsFor = map[string][]string{}
	if len(pkg.CodegenHeaderConsumers) == 0 {
		return byDir, labelsFor, nil
	}
	// Accumulate the package-local header set per producing dir across all
	// consumers: each producing package gets one wrapper that is the union
	// of every generated header any consumer needs from it.
	hdrsByDir := map[string]map[string]bool{}
	for _, outs := range pkg.CodegenHeaderConsumers {
		for _, o := range outs {
			// A native-rule output (cc_proto_library's foo.pb.h) is served by a
			// direct deps edge to that rule (below) — never wrapped, since the
			// rule produces it internally rather than as a standalone file.
			if _, native := pkg.NativeRuleConsumerLabels[o]; native {
				continue
			}
			dir := p.deepestPkg(o)
			rel, ok := relUnder(dir, o)
			if !ok {
				continue
			}
			if hdrsByDir[dir] == nil {
				hdrsByDir[dir] = map[string]bool{}
			}
			hdrsByDir[dir][rel] = true
		}
	}
	// Guard the reserved wrapper name: a real same-named target in a
	// producing package would be a duplicate Bazel target (load error), and
	// renaming isn't safe here (the consumer-side label and its per-item keep
	// marker key off this exact name). Fail fast with a clear message rather
	// than emit a BUILD that won't load.
	for _, t := range pkg.Targets {
		if t.Name != generatedIncludesName {
			continue
		}
		if d := p.targetDir(t.Name); hdrsByDir[d] != nil {
			return nil, nil, fmt.Errorf("split-packages: package %q already declares a target named %q, which the converter reserves for tablegen-consumer generated-header wiring — rename the project target", dirKey(d), generatedIncludesName)
		}
	}
	for dir, set := range hdrsByDir {
		hdrs := sliceutil.SortedKeys(set)
		byDir[dir] = append(byDir[dir], ir.Target{
			Name:        generatedIncludesName,
			Kind:        ir.KindCCLibrary,
			TextualHdrs: hdrs,
			// includes=["."] supplies the genfiles include root so a consumer
			// #includes the .inc by its package-relative path — matching
			// headerLibTarget, which sets it for every include root. The
			// package base makes "." the element package (e.g.
			// elements/<name>), not the workspace root, so Bazel's
			// root-include guard doesn't fire.
			Includes:   []string{"."},
			Visibility: []string{"//visibility:public"},
			// Tag so addKeepMarkers whole-rule-keeps the synthesized wrapper
			// by tag (gazelle would delete a cc_library with no on-disk srcs)
			// without mistaking a user rule that shares the name.
			Tags: []string{generatedIncludesTag},
		})
	}
	for cons, outs := range pkg.CodegenHeaderConsumers {
		seen := map[string]bool{}
		var labels []string
		for _, o := range outs {
			// A native-rule output resolves to a DIRECT deps edge on the native
			// rule's own label (the cc_proto_library that produces it), not the
			// per-dir generated_includes wrapper. Unlike that wrapper — a
			// converter invention around a file gazelle can't see, so it needs a
			// `# keep` (markGeneratedHeaderDeps) — this is the IDIOMATIC rule
			// gazelle itself generates and resolves `#include "foo.pb.h"` to, so
			// a maintenance pass preserves the edge on its own (no keep marker).
			if name, native := pkg.NativeRuleConsumerLabels[o]; native {
				label := targetLabel(p, name)
				if !seen[label] {
					seen[label] = true
					labels = append(labels, label)
				}
				continue
			}
			dir := p.deepestPkg(o)
			if _, ok := relUnder(dir, o); !ok {
				continue
			}
			label := crossPkgLabel(p, dir, generatedIncludesName)
			if !seen[label] {
				seen[label] = true
				labels = append(labels, label)
			}
		}
		sort.Strings(labels)
		labelsFor[cons] = labels
	}
	return byDir, labelsFor, nil
}

// wrapperDirs returns the directories of the wrappers of generatedHeaderWrappers by label.
func (p *splitPlan) wrapperDirs(wrappers map[string][]ir.Target) map[string]string {
	dirs := make(map[string]string, len(wrappers))
	for dir := range wrappers {
		dirs[crossPkgLabel(p, dir, generatedIncludesName)] = dir
	}
	return dirs
}

// inheritGeneratedHeaders finds the generated headers that libraries keep private, and that
// what depends on these searches for as well. Targets don't always declare that they need such
// headers. CMake generates them before it compiles the target nonetheless, as it does
// everything for a library first.
//
// It adds to the labels of generatedHeaderWrappers, and returns directories to add to the
// includes of targets.
func (p *splitPlan) inheritGeneratedHeaders(pkg *ir.Package, labels map[string][]string, wrapperDirs map[string]string) map[string][]string {
	byName := make(map[string]*ir.Target, len(pkg.Targets))
	// What each library has that those that depend on it don't get.
	privateLabels, privateDirs := map[string][]string{}, map[string][]string{}
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		byName[t.Name] = t
		for _, label := range labels[t.Name] {
			if dir, isWrapper := wrapperDirs[label]; isWrapper && hasPrivateHeadersFrom(*t, dir) {
				privateLabels[t.Name] = append(privateLabels[t.Name], label)
			}
		}
		for _, inc := range t.Includes {
			if dir := normDir(inc); p.headerLibs[dir] != "" && isPrivateInclude(*t, dir) {
				privateDirs[t.Name] = append(privateDirs[t.Name], dir)
			}
		}
	}
	includes := map[string][]string{}
	if len(privateLabels) == 0 && len(privateDirs) == 0 {
		return includes
	}
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		searched := searchedDirs(*t)
		if len(searched) == 0 {
			continue
		}
		for _, lib := range libraryClosure(t, byName) {
			for _, label := range privateLabels[lib] {
				if isBelowAny(wrapperDirs[label], searched) && !slices.Contains(labels[t.Name], label) {
					labels[t.Name] = append(labels[t.Name], label)
				}
			}
			for _, dir := range privateDirs[lib] {
				if slices.Contains(searched, dir) && !slices.Contains(includes[t.Name], dir) {
					includes[t.Name] = append(includes[t.Name], dir)
				}
			}
		}
		sort.Strings(labels[t.Name])
	}
	return includes
}

// searchedDirs returns the directories that t searches for headers.
func searchedDirs(t ir.Target) []string {
	var dirs []string
	for _, inc := range slices.Concat(t.Includes, t.PrivateIncludes, t.BuildIncludes) {
		dirs = append(dirs, normDir(inc))
	}
	return dirs
}

// appendNewDirs returns includes with the ones of dirs that it lacks.
func appendNewDirs(includes, dirs []string) []string {
	all := slices.Clone(includes)
	for _, dir := range dirs {
		if !slices.ContainsFunc(all, func(inc string) bool { return normDir(inc) == dir }) {
			all = append(all, dir)
		}
	}
	return all
}

// isBelowAny returns whether dir is one of parents, or in one.
func isBelowAny(dir string, parents []string) bool {
	return slices.ContainsFunc(parents, func(parent string) bool {
		_, below := relUnder(parent, dir)
		return below
	})
}

// libraryClosure returns the names of all targets that t depends on, directly or not.
func libraryClosure(t *ir.Target, byName map[string]*ir.Target) []string {
	seen := map[string]bool{t.Name: true}
	var names []string
	todo := []*ir.Target{t}
	for len(todo) > 0 {
		user := todo[0]
		todo = todo[1:]
		for _, dep := range slices.Concat(user.Deps, user.ImplementationDeps) {
			name := strings.TrimPrefix(dep, ":")
			if lib := byName[name]; lib != nil && !seen[name] {
				seen[name] = true
				names = append(names, name)
				todo = append(todo, lib)
			}
		}
	}
	return names
}

// addGeneratedHeaderDeps makes rt, which t became, depend on the libraries with generated
// headers in labels. Those in directories that its dependents don't search stay private: these
// could have a header of the same name themselves, such as the options of each linker in LLD.
func addGeneratedHeaderDeps(rt *ir.Target, t ir.Target, labels []string, wrapperDirs map[string]string) {
	if len(labels) == 0 {
		return
	}
	rt.Deps, rt.ImplementationDeps = slices.Clone(rt.Deps), slices.Clone(rt.ImplementationDeps)
	for _, label := range labels {
		if dir, isWrapper := wrapperDirs[label]; isWrapper && hasPrivateHeadersFrom(t, dir) {
			rt.ImplementationDeps = append(rt.ImplementationDeps, label)
		} else {
			rt.Deps = append(rt.Deps, label)
		}
	}
	sort.Strings(rt.Deps)
	sort.Strings(rt.ImplementationDeps)
}

// globSrcName derives a deterministic, package-unique filegroup name for a
// file(GLOB)-derived source group: "glob_<ext>_srcs" at a package root, or
// "<rel>_glob_<ext>_srcs" for a subdir glob (rel + ext sanitized to a legal
// identifier). The extension is taken from the pattern's trailing "*.<ext>";
// patterns without one fall back to "files".
func globSrcName(relInPkg, pattern string) string {
	// Map every char that isn't legal in a Bazel target name to "_", so an
	// extension carrying glob syntax ("*.[ch]", "*.?pp") can't leak '[' /
	// '?' / ']' into the name.
	san := func(s string) string {
		return strings.Map(func(r rune) rune {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
				return r
			default:
				return '_'
			}
		}, s)
	}
	ext := "files"
	if i := strings.LastIndex(pattern, "*."); i >= 0 {
		ext = san(pattern[i+2:])
	}
	// Disambiguate by a stable hash of the full (rel, pattern): distinct
	// globs that share rel+ext — "*.td" vs "**/*.td", "*.txt" vs
	// "foo*.txt" — must not collide into (and be wrongly deduped to) one
	// filegroup, which would point some genrules at the wrong glob.
	h := fnv.New32a()
	_, _ = h.Write([]byte(relInPkg + "\x00" + pattern))
	disc := fmt.Sprintf("%08x", h.Sum32())
	if relInPkg == "" {
		return "glob_" + ext + "_" + disc + "_srcs"
	}
	return san(relInPkg) + "_glob_" + ext + "_" + disc + "_srcs"
}

// dropGlobSrcFiles returns a copy of t with the file(GLOB)-covered sources
// (recorded on its GlobSrcGroups.Files) removed from Srcs. split serves
// those via the synthesized glob() filegroups, so the explicit entries
// would be redundant; lower keeps them in Srcs so the monolithic emitter —
// which synthesizes no filegroup — still sees the inputs.
func dropGlobSrcFiles(t ir.Target) ir.Target {
	drop := map[string]bool{}
	for _, g := range t.GlobSrcGroups {
		for _, f := range g.Files {
			drop[f] = true
		}
	}
	if len(drop) == 0 {
		return t
	}
	kept := make([]string, 0, len(t.Srcs))
	for _, s := range t.Srcs {
		if !drop[s] {
			kept = append(kept, s)
		}
	}
	t.Srcs = kept
	return t
}

// planSplit computes the split layout (per-directory BUILD plan) from a
// lowered package, as a sequence of indexing/synthesis sub-passes; each
// pass's rationale lives on its helper. Pass ORDER is load-bearing: the
// pkgSet build must precede everything that calls deepestPkg/landingDir
// (the placed index, the publicize pass, the root-walk bucketing).
func planSplit(pkg *ir.Package, local bool) *splitPlan {
	p := &splitPlan{
		sub:              map[string]string{},
		placed:           map[string]string{},
		headerLibs:       map[string]string{},
		headersIn:        map[string][]string{},
		genOuts:          map[string]bool{},
		genOutProducer:   map[string]string{},
		publicize:        map[string]bool{},
		codegenToolRoots: map[string]map[string]bool{},
	}
	for k, v := range pkg.SubPackages {
		p.sub[k] = v
	}
	// Index every generated output (genrule outs + write_file out +
	// cmake_configure_file out) so a cross-package reference to one isn't
	// double-declared via exports_files() (see splitPlan.genOuts). A
	// configure_file / file(GENERATE) lift produces its `out` at build time
	// exactly like a genrule or write_file does, so a consumer in another
	// package reaches it through the producing rule's output label
	// (//pkg:out) — emitting exports_files() for it is both wrong (the file
	// isn't a source) and a load error (the package already declares the
	// file as a generated output, so the same label can't also be a source).
	// Paths are element-root-relative slash form, the same shape as headersIn
	// entries — compared raw like the rest of split.go.
	for _, t := range pkg.Targets {
		for _, o := range t.GenruleOuts {
			p.genOuts[o] = true
			p.genOutProducer[o] = t.Name
		}
		if t.WriteFileOut != "" {
			p.genOuts[t.WriteFileOut] = true
			p.genOutProducer[t.WriteFileOut] = t.Name
		}
		if t.CMakeConfigureFile != nil && t.CMakeConfigureFile.Out != "" {
			p.genOuts[t.CMakeConfigureFile.Out] = true
			p.genOutProducer[t.CMakeConfigureFile.Out] = t.Name
		}
	}
	indexCodegenToolRoots(p, pkg)
	propagateCodegenToolRoots(p, pkg)

	incRoots, allHdrs, realNames := collectSplitIncludeRoots(pkg)
	roots := assignHeadersToRoots(p, incRoots, allHdrs)
	pruneCodegenToolRoots(p, pkg)
	synthesizeHeaderLibNames(p, roots, realNames)

	// The full sub-package set = root ∪ target-declaring dirs ∪
	// include-root dirs, longest-first so deepestPkg does longest-prefix
	// matching.
	pkgSet := map[string]struct{}{"": {}}
	for _, d := range p.sub {
		pkgSet[normDir(d)] = struct{}{}
	}
	// Per-target native-rule placements (NativeRuleSpec.SubPackage) — the
	// name-keyed p.sub can't represent two same-named rules in different
	// packages, so add each carried dir directly or the clashing package would
	// be missing from the set.
	for _, t := range pkg.Targets {
		if t.NativeRule != nil && t.NativeRule.SubPackage != "" {
			pkgSet[normDir(t.NativeRule.SubPackage)] = struct{}{}
		}
	}
	for r := range p.headerLibs {
		pkgSet[normDir(r)] = struct{}{}
	}
	for d := range pkgSet {
		p.pkgs = append(p.pkgs, d)
	}
	sort.Slice(p.pkgs, func(i, j int) bool {
		if len(p.pkgs[i]) != len(p.pkgs[j]) {
			return len(p.pkgs[i]) > len(p.pkgs[j])
		}
		return p.pkgs[i] < p.pkgs[j]
	})

	// Index every target's landing dir (where the partition actually places it
	// — incl. synthesized producers homed by their output path, which carry no
	// SubPackages entry). Needs p.pkgs ready (landingDir → deepestPkg). Lets a
	// cross-package consumer (e.g. cmake_config_bundle's filegroup srcs) relabel
	// a ":<name>" ref whose producer was re-homed into a sub-package.
	for _, t := range pkg.Targets {
		p.placed[t.Name] = p.landingDir(t, local)
		if t.SharedLibName != "" {
			p.placed[t.Name+"_shared"] = p.placed[t.Name] // emitted next to it
		}
	}

	computeSplitPublicize(p, pkg, local)
	synthesizeRootHdrLibs(p, pkg, local, realNames)
	return p
}

// indexCodegenToolRoots indexes codegen-tool → output-roots (see
// splitPlan.codegenToolRoots): for each genrule with tools, the first path
// component of every out is a root its tools must not header-dep on.
func indexCodegenToolRoots(p *splitPlan, pkg *ir.Package) {
	for _, t := range pkg.Targets {
		if t.Kind != ir.KindGenrule || len(t.GenruleTools) == 0 {
			continue
		}
		roots := map[string]bool{}
		for _, o := range t.GenruleOuts {
			if i := strings.IndexByte(o, '/'); i > 0 {
				roots[o[:i]] = true
			}
		}
		if len(roots) == 0 {
			continue
		}
		for _, tool := range t.GenruleTools {
			if strings.HasPrefix(tool, "@") {
				continue // external-repo tool, not an in-element target
			}
			name := tool // bare, `:name`, or `//pkg:name` → take the target name
			if i := strings.LastIndexByte(name, ':'); i >= 0 {
				name = name[i+1:]
			}
			if name == "" {
				continue
			}
			if p.codegenToolRoots[name] == nil {
				p.codegenToolRoots[name] = map[string]bool{}
			}
			for r := range roots {
				p.codegenToolRoots[name][r] = true
			}
		}
	}
}

// propagateCodegenToolRoots propagates each tool's output-roots across its
// TRANSITIVE in-element dep closure: a lib linked into the tool
// (grpc_cpp_plugin → grpc_plugin_support) that carries the same spurious
// global gen-root include would otherwise dep the gen-root header lib and
// move the cycle one level deeper. None of a codegen tool's deps
// legitimately consume the generated protos (the gen CONSUMERS —
// grpcpp_channelz, grpc++_reflection — aren't in the plugin's closure), so
// suppressing the root across the closure is safe.
func propagateCodegenToolRoots(p *splitPlan, pkg *ir.Package) {
	if len(p.codegenToolRoots) == 0 {
		return
	}
	inElem := map[string]bool{}
	for _, t := range pkg.Targets {
		inElem[t.Name] = true
	}
	resolveName := func(lbl string) string {
		if lbl == "" || strings.HasPrefix(lbl, "@") {
			return ""
		}
		if i := strings.LastIndexByte(lbl, ':'); i >= 0 {
			lbl = lbl[i+1:]
		}
		return lbl
	}
	depAdj := map[string][]string{}
	for _, t := range pkg.Targets {
		var ds []string
		for _, d := range append(append([]string{}, t.Deps...), t.ImplementationDeps...) {
			if n := resolveName(d); n != "" && inElem[n] {
				ds = append(ds, n)
			}
		}
		depAdj[t.Name] = ds
	}
	// Snapshot the seed tools (we mutate p.codegenToolRoots while walking).
	seeds := map[string]map[string]bool{}
	for tool, roots := range p.codegenToolRoots {
		cp := map[string]bool{}
		for r := range roots {
			cp[r] = true
		}
		seeds[tool] = cp
	}
	for tool, roots := range seeds {
		seen := map[string]bool{tool: true}
		queue := []string{tool}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, d := range depAdj[cur] {
				if seen[d] {
					continue
				}
				seen[d] = true
				queue = append(queue, d)
				if p.codegenToolRoots[d] == nil {
					p.codegenToolRoots[d] = map[string]bool{}
				}
				for r := range roots {
					p.codegenToolRoots[d][r] = true
				}
			}
		}
	}
}

// pruneCodegenToolRoots keeps only the output-roots whose header lib (or one
// nested below it, which it forwards) holds headers that a tool generates.
// There is no cycle to prevent otherwise, and without the header lib nothing
// puts the root on the include path: LLVM's llvm-min-tblgen writes
// include/llvm/**/*.inc, but include/'s header lib only has the headers of the
// source tree and configured ones, that all libraries linked into it need.
func pruneCodegenToolRoots(p *splitPlan, pkg *ir.Package) {
	byTool := map[string]bool{}
	for _, t := range pkg.Targets {
		if t.Kind == ir.KindGenrule && len(t.GenruleTools) > 0 {
			for _, o := range t.GenruleOuts {
				byTool[o] = true
			}
		}
	}
	generated := map[string]bool{}
	for r, hdrs := range p.headersIn {
		if slices.ContainsFunc(hdrs, func(h string) bool { return byTool[h] }) {
			// r and all directories above it.
			for dir := r; dir != ""; dir = pathDir(dir) {
				generated[dir] = true
			}
		}
	}
	for _, roots := range p.codegenToolRoots {
		for r := range roots {
			if !generated[r] {
				delete(roots, r)
			}
		}
	}
}

// collectSplitIncludeRoots collects every include-root dir and the union
// of every target's headers so header-library synthesis can glob the
// right files, plus the real target names for uniqueness checks.
func collectSplitIncludeRoots(pkg *ir.Package) (incRoots, allHdrs, realNames map[string]struct{}) {
	incRoots = map[string]struct{}{}
	allHdrs = map[string]struct{}{}
	realNames = map[string]struct{}{}
	for _, t := range pkg.Targets {
		realNames[t.Name] = struct{}{}
		for _, inc := range t.Includes {
			// An unresolved generator expression ("$<…>") is never a real
			// include root — synthesizing a header lib for it produces an
			// invalid Bazel target name ("$<…>_headers") that aborts the
			// emit. ToIR's dropGenexIncludeDirs strips these upstream; this
			// is a backstop so emit can't be aborted by one that slips past.
			if strings.Contains(inc, "$<") {
				continue
			}
			incRoots[normDir(inc)] = struct{}{}
		}
		// PRIVATE target_include_directories ride in Copts as element-relative
		// `-I<dir>`/`-isystem<dir>`. A PRIVATE-only dir (no target lists it as a
		// public include) gets no header lib otherwise, so its headers never
		// stage and a bare `#include` fails despite the -I (SDL's
		// `src`→SDL_internal.h, mbedtls's `tests/include`→test/ssl_helpers.h).
		// Treat element-relative -I copt dirs as include roots so a header lib
		// synthesizes for them too (its hdrs are now populated — lower added the
		// PRIVATE dirs to its discoverHeaders walk); rewriteTarget then wires the
		// lib as a private header dep and drops the bare -I. Absolute (system)
		// and genex dirs are skipped — no in-tree headers to stage.
		for _, c := range t.Copts {
			dir, ok := includeDirFromCopt(c)
			if !ok {
				continue
			}
			n := normDir(dir)
			if n == "" || strings.HasPrefix(n, "/") || strings.Contains(n, "$<") {
				continue
			}
			incRoots[n] = struct{}{}
		}
		for _, h := range t.Hdrs {
			allHdrs[h] = struct{}{}
		}
	}
	return incRoots, allHdrs, realNames
}

// assignHeadersToRoots assigns each header to the include-root it lives
// under (longest match wins so nested include roots claim their own
// headers), filling p.headersIn and returning the longest-first root list.
func assignHeadersToRoots(p *splitPlan, incRoots, allHdrs map[string]struct{}) []string {
	roots := make([]string, 0, len(incRoots))
	for r := range incRoots {
		roots = append(roots, r)
	}
	// Longest first for longest-prefix assignment.
	sort.Slice(roots, func(i, j int) bool {
		if len(roots[i]) != len(roots[j]) {
			return len(roots[i]) > len(roots[j])
		}
		return roots[i] < roots[j]
	})
	for h := range allHdrs {
		for _, r := range roots {
			if _, ok := relUnder(r, h); ok {
				p.headersIn[r] = append(p.headersIn[r], h)
				break
			}
		}
	}
	return roots
}

// synthesizeHeaderLibNames synthesizes a deterministic, unique header-lib
// name per include-root (unique vs real targets and other header libs).
func synthesizeHeaderLibNames(p *splitPlan, roots []string, realNames map[string]struct{}) {
	for _, r := range roots {
		name := headerLibName(r)
		base := name
		for i := 1; ; i++ {
			if _, clash := realNames[name]; !clash && !hasValue(p.headerLibs, name) {
				break
			}
			name = fmt.Sprintf("%s_%d", base, i)
		}
		p.headerLibs[r] = name
	}
}

// computeSplitPublicize publicizes any producer whose generated output is
// referenced directly (in srcs) by a consumer landing in a DIFFERENT
// package — the producer's private default would make that output
// unreachable cross-package (Bazel "target X is not visible from Y", e.g.
// curl's `tool_hugehelp.c` genrule in //src consuming the
// `docs/cmdline-opts/curl.txt` output of a root-package genrule). Needs
// p.pkgs (deepestPkg / landingDir), hence after the pkgSet build. Computed
// before the emit loop so a producer processed before its consumer still
// gets the bump.
func computeSplitPublicize(p *splitPlan, pkg *ir.Package, local bool) {
	publicizeIfCrossPkgGen := func(path, consumerDir, selfName string) {
		prod, ok := p.genOutProducer[path]
		if !ok || prod == selfName {
			return
		}
		if p.deepestPkg(path) != consumerDir {
			p.publicize[prod] = true
		}
	}
	// A direct intra-element target ref (":<name>", e.g. cmake_config_bundle's
	// filegroup srcs pointing at the per-file write_file generators) likewise
	// needs the producer public when it lands in a different package than the
	// consumer — rewriteTarget relabels the ref cross-package, so a private
	// producer would be unreachable.
	publicizeIfCrossPkgTarget := func(ref, consumerDir, selfName string) {
		name, ok := strings.CutPrefix(ref, ":")
		if !ok || name == selfName {
			return
		}
		if d, known := p.placed[name]; known && d != consumerDir {
			p.publicize[name] = true
		}
	}
	for _, t := range pkg.Targets {
		consumerDir := p.landingDir(t, local)
		for _, s := range t.Srcs {
			publicizeIfCrossPkgGen(s, consumerDir, t.Name)
			publicizeIfCrossPkgTarget(s, consumerDir, t.Name)
		}
		// hdrs/textual_hdrs that are a GENERATED output owned by another package
		// are referenced by a direct cross-package file label too (rewriteTarget),
		// so the producer needs publicizing just like a cross-package src — e.g. a
		// cc_library that lists a sibling-package tablegen .inc directly in hdrs.
		for _, h := range t.Hdrs {
			publicizeIfCrossPkgGen(h, consumerDir, t.Name)
		}
		for _, h := range t.TextualHdrs {
			publicizeIfCrossPkgGen(h, consumerDir, t.Name)
		}
		// data file paths referencing a generated output owned by another
		// package (VTK's wrap-hierarchy .args/.data response files) become
		// cross-package file labels (rewriteDataEntries), so the producing
		// write_file/genrule needs publicizing exactly like a cross-package
		// src; ":x" build-order refs need it like any cross-package target ref.
		for _, d := range t.Data {
			publicizeIfCrossPkgGen(d, consumerDir, t.Name)
			publicizeIfCrossPkgTarget(d, consumerDir, t.Name)
		}
		// A lifted cmake_configure_file's template (a generated template
		// owned by another package) and its TargetFiles/TargetObjects
		// ":name" refs get the same cross-package treatment as srcs/deps
		// once rewriteTarget relabels them.
		if t.Kind == ir.KindCMakeConfigureFile && t.CMakeConfigureFile != nil {
			if tpl := t.CMakeConfigureFile.Template; tpl != "" && !strings.HasPrefix(tpl, "//") {
				publicizeIfCrossPkgGen(tpl, consumerDir, t.Name)
			}
			for k := range t.CMakeConfigureFile.TargetFiles {
				publicizeIfCrossPkgTarget(k, consumerDir, t.Name)
			}
			for k := range t.CMakeConfigureFile.TargetObjects {
				publicizeIfCrossPkgTarget(k, consumerDir, t.Name)
			}
		}
	}
	// Synthesized include-root header libs (headerLibTarget) aren't in
	// pkg.Targets but reference their include-root's headers, cross-package-
	// labelling any header owned by a deeper package. When such a header is a
	// GENERATED output (VTK's KWSys aggregates vtksys's generated kwsys headers —
	// Base64.h, Encoding.h, …), the lib lands in the include-root package while
	// the producing genrule lives in the deeper package; publicize the producer
	// so the cross-package hdr label resolves. (Compiled-source genOuts are
	// dropped by headerLibTarget, so only header outputs matter here.)
	for inc, hs := range p.headersIn {
		for _, h := range hs {
			if p.genOuts[h] && cclang.IsCompiledSource(h) {
				continue
			}
			publicizeIfCrossPkgGen(h, inc, "")
		}
	}
}

// synthesizeRootHdrLibs is the root-walk header-lib synthesis (see
// splitPlan.rootHdrLibs). Collect the union of every RootInclude target's
// headers and bucket them by owning package (deepestPkg, which needs
// p.pkgs — hence after the pkgSet build). Only when the surface spans MORE
// THAN ONE package does the include_prefix-on-the-target path
// (rewriteTarget, the glm shape) break down — a single package keeps that
// path. In the multi-package case re-home the surface into per-package
// header libs behind one aggregate.
//
// Local regime only (opts.SourceKey==""), like the include_prefix gate this
// replaces: the SourceKey regime keeps hdrs element-root-relative (the
// emitter prefixes them to @src_<key>//:tree_dir/<path>), so re-relativizing
// + include_prefix here would emit wrong labels. Gating the synthesis off
// keeps rootHdrLibs/rootHdrAgg empty there, so emission and the
// rewriteTarget fast-path both no-op.
func synthesizeRootHdrLibs(p *splitPlan, pkg *ir.Package, local bool, realNames map[string]struct{}) {
	p.rootHdrLibs = map[string]string{}
	p.rootHdrsIn = map[string][]string{}
	rootWalk := map[string]struct{}{}
	for _, t := range pkg.Targets {
		if !t.RootInclude {
			continue
		}
		for _, h := range t.Hdrs {
			rootWalk[h] = struct{}{}
		}
	}
	byPkg := map[string][]string{}
	for h := range rootWalk {
		owner := p.deepestPkg(h)
		byPkg[owner] = append(byPkg[owner], h)
	}
	if !local || len(byPkg) <= 1 {
		return
	}
	uniqueName := func(name string) string {
		base := name
		for i := 1; ; i++ {
			_, clash := realNames[name]
			if !clash && !hasValue(p.headerLibs, name) && !hasValue(p.rootHdrLibs, name) && name != p.rootHdrAgg {
				return name
			}
			name = fmt.Sprintf("%s_%d", base, i)
		}
	}
	// Deterministic order: synthesize per-package libs in package order.
	owners := sliceutil.SortedKeys(byPkg)
	for _, owner := range owners {
		hs := byPkg[owner]
		sort.Strings(hs)
		p.rootHdrsIn[owner] = hs
		p.rootHdrLibs[owner] = uniqueName(rootHdrLibName(owner))
	}
	p.rootHdrAgg = uniqueName("element_root_headers")
}

// rewriteTarget produces the sub-package-local copy of a real target:
// re-relativize srcs/hdrs to its declaring dir, strip include-roots +
// their headers (now owned by the synthesized header libs), and rewrite
// intra-element deps to cross-package labels.
// rewriteIncludeCopts rewrites a target's bare `-I<dir>` copts that point at a
// synthesized header-lib root: it wires the header lib (so its hdrs become
// sandbox inputs) into the PRIVATE slot for library kinds (implementation_deps
// preserves PRIVATE) or deps for binary/test kinds, then drops the now-redundant
// -I copt. Copts owned by a codegen tool's output root, or already covered by a
// public include, are dropped too; everything else is kept. incRoots is updated
// in place; the (possibly-extended) private/public header-dep lists are returned
// alongside the filtered copts.
func rewriteIncludeCopts(copts []string, t ir.Target, plan *splitPlan, toolRoots map[string]bool, incRoots map[string]struct{}, privHeaderDeps, headerDeps []string) (keptCopts, outPriv, outHeader []string) {
	kept := make([]string, 0, len(copts))
	for _, c := range copts {
		dir, isInc := includeDirFromCopt(c)
		n := normDir(dir)
		if !isInc || n == "" {
			kept = append(kept, c)
			continue
		}
		if toolRoots != nil && toolRoots[n] {
			continue // codegen tool's own output root — drop (see above)
		}
		if _, already := incRoots[n]; already {
			continue // header dep already wired via a public include
		}
		name, isRoot := plan.headerLibs[n]
		if !isRoot {
			kept = append(kept, c)
			continue
		}
		incRoots[n] = struct{}{}
		label := crossPkgLabel(plan, n, name)
		if t.Kind == ir.KindCCLibrary || t.Kind == ir.KindCCInterface {
			privHeaderDeps = append(privHeaderDeps, label)
		} else {
			headerDeps = append(headerDeps, label)
		}
		// drop the now-redundant -I copt
	}
	return kept, privHeaderDeps, headerDeps
}

// relocateGenruleOuts re-relativizes a moved genrule's outputs to its new
// package dir and shrinks the matching $(RULEDIR)/<out> cmd tokens in lockstep.
// The standalone-custom-command cmd references each out as $(RULEDIR)/<out> (the
// lower-side anchorGenruleOutputsToRuledir); moving the genrule into its output's
// package shrinks the out, so the cmd must shrink too ($@ / $(location <out>)
// forms need no rewrite). Parent-dir tokens shrink longest-first (lower anchors
// multi-component parents for a make_directory of the output's dir). An out that
// sits outside this genrule's package (a rare multi-package multi-output genrule,
// not expressible in Bazel) is left element-root-relative so the breakage is
// visible. Finally, a genrule moved INTO a single-component output root has
// $(RULEDIR) pointing AT dir, so `$(RULEDIR)/<dir>` directory args
// (`--cpp_out=$(RULEDIR)/gens`) are shrunk to `$(RULEDIR)` to avoid doubling.
func relocateGenruleOuts(rt *ir.Target, t ir.Target, dir string) {
	cmd := rt.GenruleCmd
	outs := make([]string, 0, len(t.GenruleOuts))
	for _, o := range t.GenruleOuts {
		rel, ok := relUnder(dir, o)
		if !ok {
			outs = append(outs, o)
			continue
		}
		if rel != o {
			cmd = strings.ReplaceAll(cmd, "$(RULEDIR)/"+o, "$(RULEDIR)/"+rel)
			for d := pathDir(o); strings.Contains(d, "/"); d = pathDir(d) {
				if dRel, ok := relUnder(dir, d); ok && dRel != d {
					cmd = strings.ReplaceAll(cmd, "$(RULEDIR)/"+d, "$(RULEDIR)/"+dRel)
				}
			}
		}
		outs = append(outs, rel)
	}
	if dir != "" && !strings.Contains(dir, "/") {
		cmd = strings.ReplaceAll(cmd, "$(RULEDIR)/"+dir+"/", "$(RULEDIR)/")
		cmd = strings.ReplaceAll(cmd, "$(RULEDIR)/"+dir+" ", "$(RULEDIR) ")
		if strings.HasSuffix(cmd, "$(RULEDIR)/"+dir) {
			cmd = strings.TrimSuffix(cmd, "$(RULEDIR)/"+dir) + "$(RULEDIR)"
		}
	}
	cmd = ascendToOutputRoots(cmd, dir)
	rt.GenruleOuts = outs
	rt.GenruleCmd = cmd
}

// ascendToOutputRoots adjusts directory arguments naming a directory above the
// package that a genrule landed in: with gens/src/proto as the package, protoc's
// `--cpp_out=$(RULEDIR)/gens` becomes `--cpp_out=$(RULEDIR)/../..`.
func ascendToOutputRoots(cmd, dir string) string {
	up := ""
	for d := pathDir(dir); d != ""; d = pathDir(d) {
		up += "/.."
		root := "$(RULEDIR)/" + d
		var out strings.Builder
		for {
			before, after, found := strings.Cut(cmd, root)
			out.WriteString(before)
			if !found {
				break
			}
			// Not a longer path that starts with it.
			if after == "" || strings.ContainsRune(" \"';&|)", rune(after[0])) {
				out.WriteString("$(RULEDIR)" + up)
			} else {
				out.WriteString(root)
			}
			cmd = after
		}
		cmd = out.String()
	}
	return cmd
}

// relocateGenruleSrcs rewrites a moved genrule's $(execpath <src>) /
// $(location <src>) cmd references to match the relabeled srcs field
// (rewriteSrcList): a src in THIS package shrinks to its package-relative form,
// one in another package becomes the cross-package label. Mirrors
// relocateGenruleTools, but for the SRCS an in-source-workdir genrule
// references positionally (`cp $(execpath gen.py) …`). Without it the cmd keeps
// the element-root path (`$(execpath gen.py)`), which Bazel resolves against the
// genrule's moved package and fails to find. Uses the same deepestPkg / relUnder
// / crossPkgLabel logic as rewriteSrcList so the cmd ref and the srcs label
// always agree.
func relocateGenruleSrcs(rt *ir.Target, t ir.Target, dir string, plan *splitPlan) {
	cmd := rt.GenruleCmd
	for _, s := range t.Srcs {
		if strings.HasPrefix(s, ":") {
			continue
		}
		d := plan.deepestPkg(s)
		var newRef string
		if d == dir {
			newRef, _ = relUnder(dir, s)
		} else {
			file, _ := relUnder(d, s)
			if file == "" {
				continue
			}
			newRef = crossPkgLabel(plan, d, file)
		}
		if newRef == "" || newRef == s {
			continue
		}
		cmd = strings.ReplaceAll(cmd, "$(execpath "+s+")", "$(execpath "+newRef+")")
		cmd = strings.ReplaceAll(cmd, "$(location "+s+")", "$(location "+newRef+")")
	}
	rt.GenruleCmd = cmd
}

// relocateGenruleTools rewrites a moved genrule's intra-element tool labels to
// cross-package form, updating the matching $(location)/$(execpath) cmd
// references — e.g. a tablegen genrule placed in //include whose generator
// (llvm-min-tblgen) lives in //llvm/utils/TableGen. Runs in both regimes (a tool
// label is package-location-dependent either way). A ":x" prefix relabels
// directly; a BARE in-element name (no `:`, not an absolute `@repo//` / `//pkg`
// label) relabels only when the cmd references it as a Bazel label
// ($(execpath)/$(location)) — proving it's a target, not a PATH tool (grpc's
// protoc-gens genrules reference the element-root grpc_cpp_plugin this way).
func relocateGenruleTools(rt *ir.Target, t ir.Target, plan *splitPlan) {
	tools := make([]string, 0, len(t.GenruleTools))
	cmd := rt.GenruleCmd
	for _, tool := range t.GenruleTools {
		if strings.HasPrefix(tool, ":") {
			label := targetLabel(plan, strings.TrimPrefix(tool, ":"))
			tools = append(tools, label)
			cmd = strings.ReplaceAll(cmd, "$(location "+tool+")", "$(location "+label+")")
			continue
		}
		if !strings.HasPrefix(tool, "@") && !strings.HasPrefix(tool, "//") &&
			!strings.Contains(tool, ":") &&
			(strings.Contains(cmd, "$(execpath "+tool+")") || strings.Contains(cmd, "$(location "+tool+")")) {
			label := targetLabel(plan, tool)
			tools = append(tools, label)
			cmd = strings.ReplaceAll(cmd, "$(execpath "+tool+")", "$(execpath "+label+")")
			cmd = strings.ReplaceAll(cmd, "$(location "+tool+")", "$(location "+label+")")
			continue
		}
		tools = append(tools, tool)
	}
	rt.GenruleTools = tools
	rt.GenruleCmd = cmd
}

// splitFileLabel renders one element-root-relative file path for a target
// declared in package dir: package-relative when this package owns it; a
// cross-package label — plus an exports_files() need in the owning
// package, for on-disk sources (a generated file is already a target in
// its package; exports_files() over it would error, and the label
// resolves to the rule's output regardless) — when a deeper/other
// package does. ok=false when the entry isn't expressible post-split (a
// bare packaged directory, file == ""). CAUTION: ok=true with an EMPTY
// label is possible on the in-package branch (path == dir — the entry
// names the package itself); callers historically append it verbatim, a
// quirk inherited from the three pre-refactor per-attribute copies and
// preserved for byte-identical output. Don't assume ok implies a usable
// label.
func splitFileLabel(plan *splitPlan, dir, path string, exportsByDir map[string]map[string]struct{}) (string, bool) {
	if name, ok := strings.CutPrefix(path, ":"); ok {
		// A target of the element, which the split may have put in another package.
		if d, known := plan.placed[name]; known && d != dir {
			return crossPkgLabel(plan, d, name), true
		}
		return path, true
	}
	d := plan.deepestPkg(path)
	if d == dir {
		rel, _ := relUnder(dir, path)
		return rel, true
	}
	file, _ := relUnder(d, path)
	if file == "" {
		return "", false
	}
	if !plan.genOuts[path] {
		recordExportedFile(exportsByDir, d, file)
	}
	return crossPkgLabel(plan, d, file), true
}

// splitHeaderLibDeps maps a target's include roots to the synthesized
// header libs it must depend on. A codegen tool must not depend on the
// header lib of an output root it PRODUCES (cmake's global `-I<build>/gens`
// would otherwise wire grpc_cpp_plugin → gens:gens_headers → its own
// generated outputs → cycle). The tool never #includes the generated
// headers, so dropping the root is correct, not just cycle-avoidance.
// incRoots carries the matched roots for the hdr ownership check below.
//
// The ones for directories that dependents of the target don't search are in privHeaderDeps.
func splitHeaderLibDeps(t ir.Target, plan *splitPlan, toolRoots map[string]bool) (headerDeps, privHeaderDeps []string, incRoots map[string]struct{}) {
	incRoots = map[string]struct{}{}
	for _, inc := range t.Includes {
		n := normDir(inc)
		if toolRoots != nil && toolRoots[n] {
			continue
		}
		if name, ok := plan.headerLibs[n]; ok {
			incRoots[n] = struct{}{}
			if label := crossPkgLabel(plan, n, name); isPrivateInclude(t, n) {
				privHeaderDeps = append(privHeaderDeps, label)
			} else {
				headerDeps = append(headerDeps, label)
			}
		}
	}
	return headerDeps, privHeaderDeps, incRoots
}

// isPrivateInclude returns whether dependents of t don't search dir, which t does. Only
// libraries can keep that to themselves, and others don't need to.
func isPrivateInclude(t ir.Target, dir string) bool {
	return (t.Kind == ir.KindCCLibrary || t.Kind == ir.KindCCInterface) &&
		slices.ContainsFunc(t.PrivateIncludes, func(private string) bool { return normDir(private) == dir })
}

// hasPrivateHeadersFrom returns whether t only finds the headers in the package dir through
// directories that its dependents don't search.
func hasPrivateHeadersFrom(t ir.Target, dir string) bool {
	private := false
	for _, root := range searchedDirs(t) {
		if _, below := relUnder(root, dir); below {
			if !isPrivateInclude(t, root) {
				return false
			}
			private = true
		}
	}
	return private
}

// rewriteSplitHdrs drops headers now owned by a synthesized header lib and
// keeps the rest (physically under this target's dir) package-relative; a
// cross-package header with no owning header lib becomes a cross-package
// label + an exports_files() need in the owning package — the same
// treatment cross-package source FILEs get. (Dropping it, as we used to,
// loses headers a target genuinely needs: e.g. a test that pulls a sibling
// .cc cross-package whose quote-include resolves to that same package's
// sibling .h — the source-dir siblings #413 stages.) Under rootHdrFastPath
// the whole surface is dropped — it's served by the root aggregate, and the
// per-header cross-package relabel + exports_files() recording over the
// walked set is pure BUILD bloat.
func rewriteSplitHdrs(t ir.Target, dir string, plan *splitPlan, local, rootHdrFastPath bool, incRoots map[string]struct{}, exportsByDir map[string]map[string]struct{}) []string {
	var keepHdrs []string
	for _, h := range t.Hdrs {
		if rootHdrFastPath {
			break
		}
		owned := false
		for inc := range incRoots {
			if _, ok := relUnder(inc, h); ok {
				owned = true
				break
			}
		}
		if owned {
			continue
		}
		if !local {
			// SourceKey regime: hdrs become @src_<key>//: absolute labels,
			// which are package-location-independent — keep as-is.
			keepHdrs = append(keepHdrs, h)
			continue
		}
		if lbl, ok := splitFileLabel(plan, dir, h, exportsByDir); ok {
			keepHdrs = append(keepHdrs, lbl)
		}
	}
	return keepHdrs
}

// rewriteSplitTextualHdrs re-relativizes / relabels textual_hdrs the same
// way as hdrs: a textually-#included file (e.g. the synthesized
// textual-source-include lib's `src/os.cc`, or a cc_library's own textual
// header) that belongs to a deeper/other package becomes a cross-package
// file label + an exports_files() need; one in this package stays
// package-relative. (No header-lib "owned" check — textual_hdrs are
// explicit textual includes, not glob-claimed by a synthesized
// include-root header lib.) Runs for multi-package RootInclude
// (rootHdrFastPath) targets too: their textual_hdrs are NOT re-homed into
// the aggregate, so they need this rewrite to stay loadable after the
// split. In the SourceKey regime entries are left element-root-relative,
// prefixed @src_<key>//: by the emitter — package-location-independent.
func rewriteSplitTextualHdrs(t ir.Target, dir string, plan *splitPlan, local bool, exportsByDir map[string]map[string]struct{}) []string {
	var keepTextual []string
	for _, h := range t.TextualHdrs {
		if !local {
			keepTextual = append(keepTextual, h)
			continue
		}
		if lbl, ok := splitFileLabel(plan, dir, h, exportsByDir); ok {
			keepTextual = append(keepTextual, lbl)
		}
	}
	return keepTextual
}

// rewriteSplitSrcsAttr re-relativizes srcs to the declaring dir in the
// local regime, routing any entry that belongs to a deeper/other package
// to a cross-package label (files, + an exports_files() need in the
// owner) or dropping it (a bare packaged directory or a glob PATTERN —
// not expressible post-split). The flat Srcs and the per-platform
// select() arms share the rewrite so a src partitioned into a
// `select({...})` arm (SDL's platform-conditional
// src/power/linux/SDL_syspower.c, where src/ became its own package) gets
// the SAME cross-package relabel — otherwise Bazel reads the bare
// "src/..." in the arm as `//<pkg>:src/...` and fails "src is a
// subpackage". A fresh PerPlatform map is built so the shallow rt := t
// copy doesn't mutate the caller's inner maps.
func rewriteSplitSrcsAttr(rt *ir.Target, t ir.Target, dir string, plan *splitPlan, exportsByDir map[string]map[string]struct{}) {
	rewriteSrcList := func(in []string) []string {
		var out []string
		for _, s := range in {
			if t.PkgSrcsGlob {
				continue
			}
			if lbl, ok := splitFileLabel(plan, dir, s, exportsByDir); ok {
				out = append(out, lbl)
			}
		}
		return out
	}
	rt.Srcs = rewriteSrcList(t.Srcs)
	if arms, ok := t.PerPlatform["srcs"]; ok {
		newArms := make(map[string][]string, len(arms))
		for k, v := range arms {
			newArms[k] = rewriteSrcList(v)
		}
		pp := make(map[string]map[string][]string, len(rt.PerPlatform))
		for ak, av := range rt.PerPlatform {
			pp[ak] = av
		}
		pp["srcs"] = newArms
		rt.PerPlatform = pp
	}
}

// rewriteSplitGeneratedOut re-homes the single-output generator kinds into
// their placed package. Genrule outs are element-root-relative on the IR
// target; once the genrule is placed in its output's package (EmitSplit's
// partition loop), each out re-relativizes to that package dir so Bazel
// sees a package-local output (outs = ["x.cpp"], not
// ["doc/snippets/x.cpp"]) — the cmd references outputs via $@ /
// $(location), which stay correct regardless of the literal out path.
// write_file (configure_file / file(GENERATE) bake tier) and
// cmake_configure_file (lift tier) carry a single element-root-relative
// output path re-relativized the same way; CMakeConfigureFile is a pointer
// into the shared IR target, so the spec is copied before mutating to
// avoid corrupting the source package. Only the local regime re-roots
// paths; the SourceKey regime keeps element-root-relative forms (genrule
// tools relabel in both).
func rewriteSplitGeneratedOut(rt *ir.Target, t ir.Target, dir string, plan *splitPlan, local bool, exportsByDir map[string]map[string]struct{}) {
	if t.Kind == ir.KindGenrule {
		if local && len(t.GenruleOuts) > 0 {
			relocateGenruleOuts(rt, t, dir)
		}
		if len(t.GenruleTools) > 0 {
			relocateGenruleTools(rt, t, plan)
		}
		if local && len(t.Srcs) > 0 {
			relocateGenruleSrcs(rt, t, dir, plan)
		}
	}
	if local && t.Kind == ir.KindWriteFile && t.WriteFileOut != "" {
		if rel, ok := relUnder(dir, t.WriteFileOut); ok {
			rt.WriteFileOut = rel
		}
	}
	if local && t.Kind == ir.KindCMakeConfigureFile && t.CMakeConfigureFile != nil {
		if spec := rewriteConfigureFileSpec(t, dir, plan, exportsByDir); spec != nil {
			rt.CMakeConfigureFile = spec
		}
	}
}

// rewriteTarget rewrites one target for its split package: per-attribute
// sub-passes re-anchor paths and relabel intra-element references for the
// package the target landed in. Each block's rationale lives on its
// helper.
func rewriteTarget(t ir.Target, dir string, plan *splitPlan, local bool, exportsByDir map[string]map[string]struct{}) ir.Target {
	rt := t

	// strip_include_prefix is element-root-relative in the IR (lower computes it
	// against cmakeSrc), but Bazel resolves a RELATIVE strip_include_prefix
	// against the target's PACKAGE. For a target re-homed into a sub-package
	// (local split), the element-relative form then double-counts the package
	// path — VTK's Utilities/octree lands in package elements/vtk/Utilities/octree
	// yet keeps strip_include_prefix="Utilities/octree", which Bazel resolves to
	// elements/vtk/Utilities/octree/Utilities/octree (headers under octree/* are
	// "not under the strip prefix"). Re-emit it in the unambiguous repo-root
	// absolute form (/<base>/<strip>) for sub-package targets; root-package
	// targets (dir=="") keep the relative form, so non-split members don't churn.
	if local && dir != "" && dir != "." && rt.StripIncludePrefix != "" && plan.base != "" {
		rt.StripIncludePrefix = "/" + plan.base + "/" + rt.StripIncludePrefix
	}

	// cc_import's static_library/shared_library are single element-root-relative
	// artifact paths (e.g. install-export's "lib/libzstd.so"). When the
	// artifact's dir is a sub-package, the bare path is an invalid same-package
	// label ("lib is a subpackage"); relabel it cross-package. NOT gated on
	// `local`: this is about emitted-BUILD package boundaries (which a split
	// creates in both regimes), not src/hdr path framing — the same reason deps
	// rewrite to cross-package labels under SourceKey too. A non-sub-package
	// path returns unchanged, so the SourceKey/non-split cases don't churn.
	if rt.Kind == ir.KindCCImport {
		rt.StaticLibrary = relabelImportArtifact(plan, dir, rt.StaticLibrary)
		rt.SharedLibrary = relabelImportArtifact(plan, dir, rt.SharedLibrary)
	}

	// Multi-package RootInclude fast-path (abseil's element-root grant spanning
	// many packages): planSplit re-homed the HEADER surface (every RootInclude
	// target's t.Hdrs) into per-package header libs behind plan.rootHdrAgg, so
	// this target drops its now-redundant copy of (nearly) all element headers and
	// instead depends on the aggregate (wired at the bottom). Computed up front
	// so the hdr rewrite SKIPS this target. Local-only, matching the synthesis
	// gate (the SourceKey regime keeps hdrs element-root-relative and never
	// synthesizes the libs). Only Hdrs are re-homed — textual_hdrs are NOT
	// collected into the root-walk surface, so they keep their normal rewrite.
	rootHdrFastPath := local && t.RootInclude && plan.rootHdrAgg != ""

	// Header libs this target must depend on (one per include-root it
	// referenced), plus the residual includes (none, after the split).
	// headerDeps feed the consumer-visible deps (PUBLIC/INTERFACE
	// includes, which propagate); privHeaderDeps feed the non-propagating
	// implementation_deps (PRIVATE includes — see the copt scan below).
	toolRoots := plan.codegenToolRoots[t.Name]
	headerDeps, privHeaderDeps, incRoots := splitHeaderLibDeps(t, plan, toolRoots)
	rt.Includes = nil

	// PRIVATE target_include_directories ride in Copts as "-I<dir>" /
	// "-isystem<dir>" rather than t.Includes, so lower can honour cmake's
	// PRIVATE-doesn't-propagate semantics (Bazel's `includes` attribute is
	// consumer-visible; copts aren't). Under --split-packages that breaks
	// when <dir> is a synthesized header-lib root: the bare "-I<dir>" sets
	// the search path but leaves that package's headers undeclared as
	// inputs, so the sandbox can't find them (fmt's posix-mock-test:
	// `#include <fmt/os.h>` via a PRIVATE -Iinclude into the split-out
	// //include package — R_X86_64 "No such file or directory"). Wire the
	// header lib so its hdrs become inputs, routing it like lower routes a
	// PRIVATE link: implementation_deps on cc_library/cc_interface (the
	// non-propagating slot that preserves PRIVATE) and deps on
	// binary/test kinds (no implementation_deps bucket; no consumers to
	// leak to). The "-I<dir>" copt is then redundant with the header lib's
	// includes=["."] — drop it, mirroring the public-include path above.
	if len(rt.Copts) > 0 {
		rt.Copts, privHeaderDeps, headerDeps = rewriteIncludeCopts(rt.Copts, t, plan, toolRoots, incRoots, privHeaderDeps, headerDeps)
	}

	rt.Hdrs = rewriteSplitHdrs(t, dir, plan, local, rootHdrFastPath, incRoots, exportsByDir)
	if len(t.TextualHdrs) > 0 {
		rt.TextualHdrs = rewriteSplitTextualHdrs(t, dir, plan, local, exportsByDir)
	}

	// (SourceKey regime: srcs/hdrs are left element-root-relative;
	// EmitWithOptions prefixes them with @src_<key>//: unchanged.)
	if local {
		rewriteSplitSrcsAttr(&rt, t, dir, plan, exportsByDir)
	}

	rewriteSplitGeneratedOut(&rt, t, dir, plan, local, exportsByDir)

	// Rewrite intra-element deps (":x") to cross-package labels. PRIVATE
	// include-dir header libs (privHeaderDeps) ride implementation_deps so
	// they don't propagate to consumers; PUBLIC ones ride deps.
	rt.Deps = rewriteDeps(t.Deps, plan, headerDeps)
	rt.ImplementationDeps = rewriteDeps(t.ImplementationDeps, plan, privHeaderDeps)
	// dynamic_deps (faithful-SHARED) carry intra-element ":<lib>_shared" refs —
	// same target-ref shape as deps, so rewriteDeps relabels them to the right
	// cross-package label when the consumer and the cc_shared_library land in
	// different split packages.
	rt.DynamicDeps = rewriteSharedDeps(t.DynamicDeps, plan)
	rt.SharedLibDynamicDeps = rewriteSharedDeps(t.SharedLibDynamicDeps, plan)
	if local {
		rt.LinkOpts, rt.AdditionalLinkerInputs = rewriteLinkerInputs(t.LinkOpts, t.AdditionalLinkerInputs, plan, dir, exportsByDir)
		rt.SharedLibUserLinkFlags, rt.SharedLibAdditionalLinkerInputs = rewriteLinkerInputs(t.SharedLibUserLinkFlags, t.SharedLibAdditionalLinkerInputs, plan, dir, exportsByDir)
	}
	// Data mixes two entry shapes: add_dependencies-derived intra-element
	// TARGET refs (":x", build-order only) and consumer-attributed FILE paths
	// (element-root-relative — VTK's wrap-hierarchy .args/.data response
	// files attached by the file(GENERATE) consumer attribution). Refs
	// relabel like deps — else a sub-package consumer's `:LLVMAnalysis`
	// resolves to its OWN package (LLVM's lib/Frontend/Atomic →
	// "missing input file"). Paths relabel like srcs — package-relative when
	// owned by this package, a cross-package file label otherwise. Pre-fix,
	// path entries passed through VERBATIM and resolved against the
	// consumer's package, analysis-failing for every consumer not at the
	// element root (VTK's IOInfovis: 80 missing inputs naming other modules'
	// hierarchy args).
	rt.Data = rewriteDataEntries(t.Data, plan, dir, local, exportsByDir)

	// An alias's `actual` is an intra-element target reference too — relabel
	// it to the target's real package the same way deps are. Aliases land in
	// their declaring package (for abseil's absl::* / googletest's GTest::*
	// the helper macro puts them in the root element package), but the target
	// they point at often splits into a subpackage; the bare ":x" then no
	// longer resolves and Bazel reads it as a missing same-package input file.
	if t.Kind == ir.KindAlias && strings.HasPrefix(t.AliasActual, ":") {
		rt.AliasActual = targetLabel(plan, strings.TrimPrefix(t.AliasActual, ":"))
	}

	// Multi-package RootInclude (abseil's element-root grant spanning many
	// packages): planSplit re-homed the whole element-root header surface into
	// per-package header libs behind the aggregate, because include_prefix on the
	// target itself (the glm path below) can't carry headers that re-home into
	// OTHER packages. Drop this target's now-redundant header copy (the hdr
	// rewrite already skipped relabeling it) and depend on the aggregate — every
	// walked header is re-provided there at its include_prefix-restored `<pkg>/...`
	// path, so the target's own `#include "<pkg>/foo.h"` resolves. textual_hdrs are
	// left as the textual rewrite produced them (not re-homed into the aggregate).
	// (rewriteDeps is idempotent over the already-labeled rt.Deps; it folds in the
	// aggregate label and re-sorts. The single-package shape leaves rootHdrAgg
	// empty and falls through.)
	if rootHdrFastPath {
		rt.Hdrs = nil
		rt.Deps = rewriteDeps(rt.Deps, plan, []string{crossPkgLabel(plan, "", plan.rootHdrAgg)})
		return rt
	}

	// A target whose headers are include-rooted at the element root
	// (RootInclude — cmake's target_include_directories(${CMAKE_SOURCE_DIR}),
	// which lower can't emit as includes=[""]) loses that root-relative prefix
	// when it re-homes into a subpackage: `glm/foo.hpp` becomes package-local
	// `foo.hpp`, so `#include <glm/foo.hpp>` no longer resolves. Restore it with
	// include_prefix=<package dir> — Bazel re-prepends the dir to this target's
	// header paths for both its own compilation and its consumers (the
	// self-contained shape gazelle_cc also emits; no parent-package header lib
	// or cross-package up-reference needed).
	//
	// Gated to the LOCAL regime with all-package-local headers: the SourceKey
	// regime keeps hdrs element-root-relative (they already carry the prefix —
	// include_prefix would double it to `glm/glm/foo.hpp`), and a cross-package
	// header label (`//pkg:h`) would be wrongly prefixed too (include_prefix
	// applies uniformly to every hdr). glm's single-package header set in the
	// local regime satisfies both.
	if local && t.RootInclude && dir != "" && rt.IncludePrefix == "" &&
		allPackageLocalHdrs(rt.Hdrs) && allPackageLocalHdrs(rt.TextualHdrs) {
		rt.IncludePrefix = dir
	}
	if searchesOwnPackage(t, dir, plan) && !slices.Contains(rt.Includes, ".") {
		rt.Includes = append(slices.Clone(rt.Includes), ".")
	}
	// A producer whose generated output is consumed cross-package (see
	// plan.publicize) must be public so the output is reachable from the
	// consumer's package — its outputs inherit this visibility.
	if plan.publicize[t.Name] {
		rt.Visibility = []string{"//visibility:public"}
	}
	// Dedup srcs (order-preserving): a single relativized label may appear
	// twice when two distinct codemodel source paths collapse to one package-
	// relative form — e.g. mbedtls generates error.c into the build dir AND
	// commits a same-named source, both normalizing to "error.c". Bazel rejects
	// duplicate srcs ("attribute srcs has duplicate entries"), so emit each once.
	// No-op (no churn) for the dup-free common case.
	rt.Srcs = dedupKeepOrder(rt.Srcs)
	return rt
}

// searchesOwnPackage reports whether a RootInclude target needs
// includes = ["."] because it stays in the element's root package: its headers
// keep their path, but that is relative to the package, which is not searched
// unless it is the root of the workspace. The attribute is only valid if it
// isn't.
func searchesOwnPackage(t ir.Target, dir string, plan *splitPlan) bool {
	return t.RootInclude && dir == "" && plan.base != "" &&
		(hasSubdirPath(t.Hdrs) || hasSubdirPath(t.TextualHdrs))
}

// hasSubdirPath reports whether any of the paths has a directory component.
func hasSubdirPath(paths []string) bool {
	return slices.ContainsFunc(paths, func(p string) bool { return strings.Contains(p, "/") })
}

// dedupKeepOrder returns s with later duplicate entries removed, preserving
// first-occurrence order. Returns s unchanged when it has no duplicates.
func dedupKeepOrder(s []string) []string {
	if len(s) < 2 {
		return s
	}
	seen := make(map[string]struct{}, len(s))
	out := s[:0:0]
	dup := false
	for _, v := range s {
		if _, ok := seen[v]; ok {
			dup = true
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	if !dup {
		return s
	}
	return out
}

// allPackageLocalHdrs reports whether every header entry is a package-local
// path (not a cross-package "//…" or external "@…" label). include_prefix
// applies uniformly to all of a target's hdrs, so it's only safe to set when
// none of them already live in (or point at) another package.
func allPackageLocalHdrs(hdrs []string) bool {
	for _, h := range hdrs {
		if strings.HasPrefix(h, "//") || strings.HasPrefix(h, "@") {
			return false
		}
	}
	return true
}

// rewriteSharedDeps relabels faithful-SHARED dynamic_deps (":<lib>_shared" /
// "//pkg:<lib>_shared"). The cc_shared_library WRAPPER is synthesized in emit
// (not a planned ir.Target), so the plan can't locate "<lib>_shared" directly —
// but it lives in the SAME package as its impl "<lib>". So strip the "_shared"
// suffix, resolve the base lib's cross-package label via rewriteDeps, then
// re-append "_shared". Labels without the suffix (defensive) pass through.
func rewriteSharedDeps(deps []string, plan *splitPlan) []string {
	if len(deps) == 0 {
		return nil
	}
	var bases []string
	for _, d := range deps {
		bases = append(bases, strings.TrimSuffix(d, "_shared"))
	}
	resolved := rewriteDeps(bases, plan, nil)
	out := make([]string, 0, len(resolved))
	for _, r := range resolved {
		out = append(out, r+"_shared")
	}
	return out
}

// rewriteLinkerInputs relabels the files that flags of the linker use, such as version scripts,
// and the $(location) of these in the flags.
func rewriteLinkerInputs(flags, inputs []string, plan *splitPlan, dir string, exportsByDir map[string]map[string]struct{}) (newFlags, newInputs []string) {
	if len(inputs) == 0 {
		return flags, inputs
	}
	newFlags = slices.Clone(flags)
	for _, input := range inputs {
		label, ok := splitFileLabel(plan, dir, input, exportsByDir)
		if !ok {
			label = input
		}
		newInputs = append(newInputs, label)
		for i, flag := range newFlags {
			newFlags[i] = strings.ReplaceAll(flag, "$(location "+input+")", "$(location "+label+")")
		}
	}
	return newFlags, newInputs
}

// rewriteDeps maps each intra-element ":x" dep to its cross-package
// label form using the split plan, leaving external ("@repo//…",
// "//…") labels untouched, and appends the supplied header-lib deps.
// The result is sorted + deduped.
func rewriteDeps(deps []string, plan *splitPlan, extra []string) []string {
	if len(deps) == 0 && len(extra) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(l string) {
		if _, ok := seen[l]; ok {
			return
		}
		seen[l] = struct{}{}
		out = append(out, l)
	}
	for _, d := range deps {
		if strings.HasPrefix(d, ":") {
			name := strings.TrimPrefix(d, ":")
			add(targetLabel(plan, name))
			continue
		}
		add(d)
	}
	for _, e := range extra {
		add(e)
	}
	sort.Strings(out)
	return out
}

// crossPkgLabel returns the cross-package label `//<pkg>:<name>` for an
// element-root-relative directory dir and a target name or package-relative
// file path (callers pass a relUnder result for files). dir == ""
// resolves to the element's root package. This is the single chokepoint for
// cross-package label formation; the named wrappers below delegate to it so
// the package-path computation lives in one place.
func crossPkgLabel(plan *splitPlan, dir, name string) string {
	if dir == "" {
		return fmt.Sprintf("//%s:%s", plan.bazelRoot(), name)
	}
	return fmt.Sprintf("//%s:%s", joinPkgPath(plan.bazelRoot(), dir), name)
}

// targetLabel returns the cross-package label for an intra-element
// target name. A name with no SubPackages entry (install-derived /
// synthesized) resolves to the root package.
func targetLabel(plan *splitPlan, name string) string {
	return crossPkgLabel(plan, plan.targetDir(name), name)
}

// relabelImportArtifact rewrites a cc_import's single library file path (its
// element-root-relative install artifact, e.g. "lib/libzstd.so") to a
// cross-package label when the artifact lives in a SUB-package of the target's
// own package. Bazel reads a bare "lib/libzstd.so" in package P as the file
// label P:lib/libzstd.so, which is invalid when "lib" is itself a package
// ("lib is a subpackage") — exactly the relabel srcs/hdrs already get. A path
// in the target's own package, or one not under any known package, is returned
// unchanged.
func relabelImportArtifact(plan *splitPlan, dir, p string) string {
	if p == "" {
		return p
	}
	d := plan.deepestPkg(p)
	if d == dir {
		return p
	}
	file, ok := relUnder(d, p)
	if !ok || file == "" {
		return p
	}
	return crossPkgLabel(plan, d, file)
}

// bazelRoot is the repo-root-relative base package path. The split plan
// stamps it once from EmitSplit's opts so label formation is consistent.
func (p *splitPlan) bazelRoot() string { return p.base }

// base is the repo-root-relative element package path; set by EmitSplit.
// (Stored on the plan so label helpers don't thread it through every
// call.)
func (p *splitPlan) setBase(b string) { p.base = b }

// recordExportedFile notes that file (a package-relative path within dir —
// from relUnder, so it may include subdirectories) must be reachable
// cross-package, so the owning package emits it in exports_files(). Single
// chokepoint for the per-package collection the rewrite paths feed.
func recordExportedFile(exportsByDir map[string]map[string]struct{}, dir, file string) {
	if exportsByDir[dir] == nil {
		exportsByDir[dir] = map[string]struct{}{}
	}
	exportsByDir[dir][file] = struct{}{}
}

// rewriteConfigureFileSpec re-homes a lifted cmake_configure_file's spec to
// its landing package: the out re-relativizes; the template — a FILE
// reference, element-root-relative at lower time — rewrites exactly like a
// srcs entry (package-relative when this package owns it, a cross-package
// file label otherwise, + exports_files when it isn't a generated output;
// pre-fix it passed through verbatim, so a re-homed rule's template resolved
// against the WRONG package: "sub/cfg.h.in" inside //sub →
// //sub:sub/cfg.h.in, nonexistent); and the label-keyed TargetFiles /
// TargetObjects (":name" intra-element refs) relabel like deps. Returns nil
// when nothing changed (the caller keeps the shared spec pointer).
func rewriteConfigureFileSpec(t ir.Target, dir string, plan *splitPlan, exportsByDir map[string]map[string]struct{}) *ir.CMakeConfigureFileSpec {
	specCopy := *t.CMakeConfigureFile
	changed := false
	if specCopy.Out != "" {
		if rel, ok := relUnder(dir, specCopy.Out); ok {
			specCopy.Out = rel
			changed = true
		}
	}
	if tpl := specCopy.Template; tpl != "" && !strings.HasPrefix(tpl, "//") {
		owner := plan.deepestPkg(tpl)
		if owner == dir {
			if rel, ok := relUnder(dir, tpl); ok {
				specCopy.Template = rel
				changed = true
			}
		} else if file, _ := relUnder(owner, tpl); file != "" {
			specCopy.Template = crossPkgLabel(plan, owner, file)
			changed = true
			if !plan.genOuts[tpl] {
				recordExportedFile(exportsByDir, owner, file)
			}
		}
	}
	relabelKeys := func(m map[string]string) map[string]string {
		if len(m) == 0 {
			return m
		}
		out := make(map[string]string, len(m))
		for k, v := range m {
			if name, ok := strings.CutPrefix(k, ":"); ok {
				out[targetLabel(plan, name)] = v
				changed = true
				continue
			}
			out[k] = v
		}
		return out
	}
	specCopy.TargetFiles = relabelKeys(specCopy.TargetFiles)
	specCopy.TargetObjects = relabelKeys(specCopy.TargetObjects)
	if !changed {
		return nil
	}
	return &specCopy
}

// rewriteDataEntries routes a target's data list to the post-split shape.
// Two entry shapes coexist (see the rewriteTarget call site): intra-element
// TARGET refs (":x") relabel like deps; element-root-relative FILE paths
// relabel like srcs — package-relative when this package owns the file, a
// cross-package file label otherwise, plus an exports_files() need when the
// cross-package file isn't a generated output (a generated one is reachable
// through its publicized producer; see publicizeIfCrossPkgGen's data walk).
// Already-qualified ("//...") entries and the non-local (SourceKey) regime
// pass through unchanged — non-local srcs stay element-root-relative too.
func rewriteDataEntries(data []string, plan *splitPlan, dir string, local bool, exportsByDir map[string]map[string]struct{}) []string {
	if len(data) == 0 {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	add := func(l string) {
		if _, ok := seen[l]; ok {
			return
		}
		seen[l] = struct{}{}
		out = append(out, l)
	}
	for _, d := range data {
		if name, ok := strings.CutPrefix(d, ":"); ok {
			add(targetLabel(plan, name))
			continue
		}
		if strings.HasPrefix(d, "//") || !local {
			add(d)
			continue
		}
		owner := plan.deepestPkg(d)
		if owner == dir {
			if rel, ok := relUnder(dir, d); ok {
				add(rel)
			}
			continue
		}
		file, _ := relUnder(owner, d)
		if file == "" {
			continue
		}
		add(crossPkgLabel(plan, owner, file))
		if !plan.genOuts[d] {
			recordExportedFile(exportsByDir, owner, file)
		}
	}
	sort.Strings(out)
	return out
}

// appendExportsFiles renders an exports_files([...]) block for the
// supplied files and appends it to an already-rendered BUILD body,
// re-canonicalizing so the result stays buildifier-clean.
func appendExportsFiles(body []byte, files map[string]struct{}) ([]byte, error) {
	names := sliceutil.SortedKeys(files)
	var b bytes.Buffer
	b.Write(body)
	if len(body) > 0 && !bytes.HasSuffix(body, []byte("\n\n")) {
		b.WriteString("\n")
	}
	b.WriteString("exports_files([")
	for i, n := range names {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q", n)
	}
	b.WriteString("])\n")
	return canonicalize(b.Bytes(), nil)
}

// --- small path / name helpers ---

// normDir normalizes a directory string to the slash form used as a
// SubPackages key: "." and "./" become "", trailing slashes dropped.
func normDir(d string) string {
	d = strings.TrimSpace(d)
	d = strings.TrimPrefix(d, "./")
	d = strings.TrimSuffix(d, "/")
	if d == "." {
		return ""
	}
	return d
}

// includeDirFromCopt extracts the directory from an include-search copt
// in the joined form lower emits for PRIVATE include dirs ("-I<dir>" or
// "-isystem<dir>"; see lower.go). It reports (dir, true) only for those
// two flags so the header-lib relabel (rewriteTarget) doesn't misfire on
// other -i* flags (-include, -iquote, -idirafter) or unrelated copts.
func includeDirFromCopt(c string) (string, bool) {
	if d := strings.TrimPrefix(c, "-isystem"); d != c {
		return d, true
	}
	if d := strings.TrimPrefix(c, "-I"); d != c {
		return d, true
	}
	return "", false
}

// relUnder returns (path-relative-to-dir, true) when p is at or below
// dir, ("", false) otherwise. dir "" means the root, where every path is
// already relative.
// pathDir returns the parent directory of a slash-separated path, or "" when
// it has no slash. String-based to match this file's path handling (normDir
// / relUnder) and to avoid path.Dir's "." result for slash-less inputs,
// which the callers' `strings.Contains(d, "/")` loop guard treats as "stop".
func pathDir(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[:i]
	}
	return ""
}

func relUnder(dir, p string) (string, bool) {
	dir = normDir(dir)
	p = strings.TrimPrefix(p, "./")
	if dir == "" {
		return p, true
	}
	if p == dir {
		return "", true
	}
	if strings.HasPrefix(p, dir+"/") {
		return strings.TrimPrefix(p, dir+"/"), true
	}
	return "", false
}

// joinPkgPath joins a repo-root base package path with an element-root-
// relative sub-directory, dropping empty segments.
func joinPkgPath(base, dir string) string {
	base = strings.Trim(base, "/")
	dir = normDir(dir)
	switch {
	case base == "" && dir == "":
		return ""
	case base == "":
		return dir
	case dir == "":
		return base
	default:
		return base + "/" + dir
	}
}

// headerLibName derives a deterministic sanitized cc_library name from an
// include-root dir: "include" → "include_headers"; "src/api" →
// "src_api_headers"; "" (root) → "root_headers".
func headerLibName(inc string) string {
	inc = normDir(inc)
	if inc == "" {
		return "root_headers"
	}
	s := strings.NewReplacer("/", "_", "-", "_", ".", "_").Replace(inc)
	return s + "_headers"
}

// rootHdrLibName derives a deterministic sanitized cc_library name for a
// per-package root-walk header lib (splitPlan.rootHdrLibs): "absl/base" →
// "absl_base_root_hdrs"; "" (root) → "root_hdrs". The "_root_hdrs" suffix is
// distinct from headerLibName's "_headers" so the two synthesis schemes never
// collide on a name.
func rootHdrLibName(dir string) string {
	dir = normDir(dir)
	if dir == "" {
		return "root_hdrs"
	}
	s := strings.NewReplacer("/", "_", "-", "_", ".", "_").Replace(dir)
	return s + "_root_hdrs"
}

// dirKey renders a sub-package dir for error messages.
func dirKey(d string) string {
	if d == "" {
		return "<root>"
	}
	return d
}

// hasValue reports whether m contains the value v.
func hasValue(m map[string]string, v string) bool {
	for _, x := range m {
		if x == v {
			return true
		}
	}
	return false
}
