package lower

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/cclang"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// neighborScan is what the sources of a package include by a path that is relative to the
// file itself, for every file that was read.
type neighborScan struct {
	hostSrc string
	found   map[string][]string
}

// includes returns which files of the source tree a file includes, where a compiler finds them
// without any -I: starting at the directory of the file.
func (s neighborScan) includes(file string) []string {
	if found, ok := s.found[file]; ok {
		return found
	}
	var found []string
	data, err := os.ReadFile(filepath.Join(s.hostSrc, filepath.FromSlash(file)))
	if err == nil {
		for _, m := range quoteIncludeRe.FindAllSubmatch(data, -1) {
			if path.IsAbs(string(m[1])) {
				continue
			}
			name := path.Join(path.Dir(file), string(m[1]))
			if name == file || name == ".." || strings.HasPrefix(name, "../") {
				continue
			}
			if info, err := os.Stat(filepath.Join(s.hostSrc, filepath.FromSlash(name))); err == nil && info.Mode().IsRegular() {
				found = append(found, name)
			}
		}
	}
	s.found[file] = found
	return found
}

// missing returns what the compiled sources include, also through other files, that isn't
// visible. The second result is the files that include these.
func (s neighborScan) missing(srcs []string, visible func(name string) bool) (missing, readers []string) {
	seen := map[string]bool{}
	files := append([]string(nil), srcs...)
	for i := 0; i < len(files); i++ {
		if seen[files[i]] {
			continue
		}
		seen[files[i]] = true
		reader := false
		for _, name := range s.includes(files[i]) {
			if !visible(name) {
				missing = append(missing, name)
				reader = true
			}
			files = append(files, name)
		}
		if reader {
			readers = append(readers, files[i])
		}
	}
	return sliceutil.SortedUnique(missing), readers
}

// targetHeaders finds out which headers targets can include. When every directory is a package,
// headers of an include directory are in a library that has the ones of all targets, and
// what uses a target only gets that library if the directory is a public one.
type targetHeaders struct {
	byName map[string]*ir.Target
	// all are the headers of any target.
	all map[string]bool
}

func newTargetHeaders(pkg *ir.Package) targetHeaders {
	h := targetHeaders{byName: make(map[string]*ir.Target, len(pkg.Targets)), all: map[string]bool{}}
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		h.byName[t.Name] = t
		for _, name := range t.Hdrs {
			h.all[name] = true
		}
	}
	return h
}

// used returns a target and everything that it gets headers from.
func (h targetHeaders) used(t *ir.Target) []*ir.Target {
	seen := map[*ir.Target]bool{t: true}
	targets := []*ir.Target{t}
	for i := 0; i < len(targets); i++ {
		deps := targets[i].Deps
		if i == 0 {
			deps = slices.Concat(deps, t.ImplementationDeps)
		}
		for _, dep := range deps {
			if d := h.byName[strings.TrimPrefix(dep, ":")]; d != nil && !seen[d] {
				seen[d] = true
				targets = append(targets, d)
			}
		}
	}
	return targets
}

// visible returns a function that tells whether a target can include a header.
func (h targetHeaders) visible(t *ir.Target) func(name string) bool {
	listed := map[string]bool{}
	directories := map[string]bool{}
	add := func(names []string, hidden map[string]bool) {
		for _, name := range names {
			if !isBelow(name, hidden) {
				listed[name] = true
			}
		}
	}
	for i, u := range h.used(t) {
		public, private := includeDirectories(u)
		for directory := range public {
			directories[directory] = true
			delete(private, directory)
		}
		if i == 0 {
			for directory := range private {
				directories[directory] = true
			}
			private = nil
			add(u.Srcs, nil)
		}
		add(u.Hdrs, private)
		add(u.TextualHdrs, nil)
		for _, attributes := range u.PerPlatform {
			for _, names := range attributes {
				add(names, private)
			}
		}
	}
	return func(name string) bool {
		return listed[name] || h.all[name] && isBelow(name, directories)
	}
}

// includeDirectories returns the include directories of a target that CMake passes on, and the
// ones that it doesn't, most of which are options of the compiler.
func includeDirectories(t *ir.Target) (public, private map[string]bool) {
	public, private = map[string]bool{}, map[string]bool{}
	for _, directory := range t.PrivateIncludes {
		private[path.Clean(directory)] = true
	}
	for _, directory := range t.Includes {
		if directory = path.Clean(directory); !private[directory] {
			public[directory] = true
		}
	}
	if t.RootInclude {
		public["."] = true
	}
	for _, flag := range t.Copts {
		for _, option := range []string{"-isystem", "-I"} {
			if directory, ok := strings.CutPrefix(flag, option); ok && directory != "" {
				private[path.Clean(directory)] = true
				break
			}
		}
	}
	return public, private
}

// isBelow returns whether a file is in one of the directories, or below it.
func isBelow(name string, directories map[string]bool) bool {
	if len(directories) == 0 {
		return false
	}
	for directory := path.Dir(name); ; directory = path.Dir(directory) {
		if directories[directory] {
			return true
		}
		if directory == "." || directory == "/" {
			return false
		}
	}
}

// declareNeighborHeaders gives targets the headers that their sources include by a path
// relative to themselves, and that no target they use has:
//
//	#include "../Target.h"
//
// A compiler finds these without an include directory, which is where the headers of a target
// otherwise come from. So nothing that CMake knows tells of them (LLVM's llvm-exegesis has one
// library per architecture, in directories below the one of the headers).
func declareNeighborHeaders(pkg *ir.Package, hostSrc string, warn io.Writer) {
	headers := newTargetHeaders(pkg)
	scan := neighborScan{hostSrc: hostSrc, found: map[string][]string{}}
	uniqueName := targetNamer(pkg)
	// Not at once, as what one target gets would hide what others lack.
	missing := make([][]string, len(pkg.Targets))
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		switch t.Kind {
		case ir.KindCCLibrary, ir.KindCCBinary, ir.KindCCTest:
		default:
			continue
		}
		var compiled []string
		for _, src := range t.Srcs {
			if cclang.IsCompiledSource(src) {
				compiled = append(compiled, src)
			}
		}
		var readers []string
		missing[i], readers = scan.missing(compiled, headers.visible(t))
		pkg.SourceByteReads = append(pkg.SourceByteReads, readers...)
	}
	var synth []ir.Target
	for i, names := range missing {
		if len(names) == 0 {
			continue
		}
		t := &pkg.Targets[i]
		attachTextualSourceIncludes(pkg, t, names, "cmake-codegen-textual-source-include", &synth, uniqueName)
		if warn != nil {
			fmt.Fprintf(warn, "lower: %s includes headers relative to its sources that it doesn't list: %s\n", t.Name, strings.Join(names, ", "))
		}
	}
	pkg.Targets = append(pkg.Targets, synth...)
}
