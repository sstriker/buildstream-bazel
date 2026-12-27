package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// headerFinder determines which files the sources of targets include. Meson's
// introspection data doesn't have these, while Bazel only lets actions see
// files that rules declare.
//
// Conditions of the preprocessor are not evaluated: headers that are only used
// on other systems are harmless.
type headerFinder struct {
	opts LowerOptions
	// generated has the outputs of custom targets, relative to the build
	// directory. These are not present yet.
	generated map[string]bool
	// configured has the targets that provide files that Meson wrote to
	// the build directory while configuring, by path relative to it.
	configured map[string]ir.Target
	includes   map[string][]string
}

// foundHeaders is what a target needs to declare. All paths are relative to
// the package.
type foundHeaders struct {
	headers []string
	textual []string
	// directories in which compilers have to look for any of these.
	directories []string
}

// Computed includes are far less common, so consider any macro that looks like
// the name of a header to be used by one.
var includeRE = regexp.MustCompile(`(?m)^[ \t]*[#%][ \t]*(?:include(?:_next)?|define[ \t]+\w+)[ \t]*(?:"([^"\n]+)"|<([^>\n]+)>)`)

func (f *headerFinder) includesOf(path string) []string {
	if found, ok := f.includes[path]; ok {
		return found
	}
	var found []string
	if body, err := os.ReadFile(path); err == nil {
		for _, m := range includeRE.FindAllSubmatch(body, -1) {
			if len(m[1]) > 0 {
				found = append(found, `"`+string(m[1]))
			} else {
				found = append(found, "<"+string(m[2]))
			}
		}
	}
	f.includes[path] = found
	return found
}

// find returns the headers for a list of sources, which are relative to the
// source root, given the flags to compile these with.
func (f *headerFinder) find(sources, parameters []string) foundHeaders {
	var result foundHeaders
	if f.opts.SourceRoot == "" {
		return result
	}
	var directories []string
	var queue []string
	seen := map[string]bool{}
	for i, p := range parameters {
		if i > 0 && parameters[i-1] == "-include" {
			queue = append(queue, "\x00\""+p)
		} else if dir, ok := strings.CutPrefix(p, "-I"); ok || i > 0 && parameters[i-1] == "-I" {
			if !filepath.IsAbs(dir) {
				dir = filepath.Join(f.opts.BuildDir, dir)
			}
			directories = append(directories, filepath.Clean(dir))
		} else if _, header, ok := strings.Cut(p, "=<"); ok && strings.HasPrefix(p, "-D") {
			queue = append(queue, "\x00<"+strings.TrimSuffix(header, ">"))
		}
	}
	for _, src := range sources {
		path := filepath.Join(f.opts.SourceRoot, src)
		seen[path] = true
		for _, include := range f.includesOf(path) {
			queue = append(queue, filepath.Dir(path)+"\x00"+include)
		}
	}
	for len(queue) > 0 {
		from, include, _ := strings.Cut(queue[0], "\x00")
		queue = queue[1:]
		search := directories
		if include[0] == '"' && from != "" {
			search = append([]string{from}, directories...)
		}
		if filepath.IsAbs(include[1:]) {
			search = []string{"/"}
		}
		for i, dir := range search {
			path := filepath.Join(dir, include[1:])
			rel, ok := f.locate(path)
			if !ok {
				continue
			}
			if search[0] != "/" && (len(search) == len(directories) || i > 0) {
				result.directories = append(result.directories, f.packageDirectory(dir))
			}
			// Sources can include each other.
			if isHeaderFile(rel) {
				result.headers = append(result.headers, rel)
			} else {
				result.textual = append(result.textual, rel)
			}
			if !seen[path] {
				seen[path] = true
				for _, include := range f.includesOf(path) {
					queue = append(queue, filepath.Dir(path)+"\x00"+include)
				}
			}
			break
		}
	}
	result.headers = sliceutil.SortedUnique(result.headers)
	result.textual = sliceutil.SortedUnique(result.textual)
	result.directories = sliceutil.SortedUnique(result.directories)
	return result
}

func isHeaderFile(path string) bool {
	switch filepath.Ext(path) {
	case ".h", ".hh", ".hpp", ".hxx", ".H", ".h++":
		return true
	}
	return false
}

// packageDirectory returns the path that a directory of either tree has in the
// package.
func (f *headerFinder) packageDirectory(dir string) string {
	if f.opts.BuildDir != "" && isUnderDir(dir, f.opts.BuildDir) {
		rel, _ := filepath.Rel(f.opts.BuildDir, dir)
		return filepath.ToSlash(rel)
	}
	return projectInclude(dir, f.opts.SourceRoot)
}

// locate returns the path that a file has in the package, if it is one of the
// project's.
func (f *headerFinder) locate(path string) (string, bool) {
	// The build directory may be below the source root.
	if f.opts.BuildDir != "" && isUnderDir(path, f.opts.BuildDir) {
		rel, err := filepath.Rel(f.opts.BuildDir, path)
		if err != nil {
			return "", false
		}
		rel = filepath.ToSlash(rel)
		return rel, f.generated[rel] || f.configure(path, rel)
	}
	if !isUnderDir(path, f.opts.SourceRoot) {
		return "", false
	}
	info, err := os.Stat(path)
	return projectInclude(path, f.opts.SourceRoot), err == nil && info.Mode().IsRegular()
}

// configure declares a target for a file that configure_file() wrote.
func (f *headerFinder) configure(path, rel string) bool {
	if _, ok := f.configured[rel]; ok {
		return true
	}
	body, err := os.ReadFile(path)
	if err != nil || !utf8.Valid(body) || bytes.Contains(body, []byte("\r")) {
		return false
	}
	f.configured[rel] = ir.Target{
		Name:             ruleName("configured_" + rel),
		Kind:             ir.KindWriteFile,
		WriteFileOut:     rel,
		WriteFileContent: strings.Split(string(body), "\n"),
		WriteFileNewline: "unix",
		Visibility:       []string{"//visibility:private"},
	}
	return true
}

// installedHeaders returns those of the source tree, which are the ones that
// other projects may include.
func (f *headerFinder) installedHeaders(plan InstallPlan) []string {
	var headers []string
	for path := range plan.Headers {
		if rel := projectInclude(path, f.opts.SourceRoot); rel != "" && rel != "." {
			headers = append(headers, rel)
		}
	}
	slices.Sort(headers)
	return headers
}

// addHeaders declares the files that the sources of a target include.
func (f *headerFinder) addHeaders(out *ir.Target, t Target, installed []string) {
	var headers []string
	for _, src := range t.TargetSources {
		if !src.IsCompile() {
			continue
		}
		sources, err := relativizeSources(src.Sources, f.opts.SourceRoot)
		if err != nil {
			continue
		}
		found := f.find(sources, src.Parameters)
		headers = append(headers, found.headers...)
		out.TextualHdrs = append(out.TextualHdrs, found.textual...)
		for _, dir := range found.directories {
			out.Includes = appendUnique(out.Includes, dir)
		}
	}
	// Generated sources can't be searched for what they include.
	for _, d := range t.Depends {
		for _, rel := range f.opts.customOutputs[d] {
			if isHeaderFile(rel) {
				headers = append(headers, rel)
				out.Includes = appendUnique(out.Includes, filepath.ToSlash(filepath.Dir(rel)))
			}
		}
	}
	if out.Kind == ir.KindCCLibrary {
		out.Hdrs = sliceutil.SortedUnique(append(append(out.Hdrs, headers...), installed...))
		out.TextualHdrs = sliceutil.SortedUnique(out.TextualHdrs)
		return
	}
	// Programs only have srcs.
	for _, header := range headers {
		out.Srcs = appendUnique(out.Srcs, header)
	}
}

// includedSources moves the files that sources of a program include, but which
// aren't headers, to a library. Programs would compile these by themselves.
func includedSources(program *ir.Target, name string) ir.Target {
	library := ir.Target{
		Name:        name,
		Kind:        ir.KindCCLibrary,
		TextualHdrs: sliceutil.SortedUnique(program.TextualHdrs),
		Visibility:  []string{"//visibility:private"},
	}
	program.TextualHdrs = nil
	program.Deps = appendUnique(program.Deps, ":"+name)
	return library
}

// addHeadersOfInputs declares what generated sources include, as far as that
// is known from the files that they get generated from: parsers have the code of
// their grammar, and those for the types of headers include these.
func (f *headerFinder) addHeadersOfInputs(out *ir.Target, t Target, generated []*ninja.Build) {
	for _, src := range t.TargetSources {
		if !src.IsCompile() {
			continue
		}
		var sources []string
		for _, build := range generated {
			for _, path := range slices.Concat(build.Inputs, build.ImplicitInputs) {
				if !filepath.IsAbs(path) {
					path = filepath.Join(f.opts.BuildDir, path)
				}
				if rel := projectInclude(filepath.Clean(path), f.opts.SourceRoot); rel != "" && !isUnderDir(path, f.opts.BuildDir) {
					sources = append(sources, rel)
				}
			}
		}
		found := f.find(sources, src.Parameters)
		for _, rel := range sources {
			if isHeaderFile(rel) {
				found.headers = append(found.headers, rel)
				found.directories = append(found.directories, filepath.ToSlash(filepath.Dir(rel)))
			}
		}
		if out.Kind == ir.KindCCLibrary {
			out.Hdrs = sliceutil.SortedUnique(append(out.Hdrs, found.headers...))
			out.TextualHdrs = sliceutil.SortedUnique(append(out.TextualHdrs, found.textual...))
		} else {
			for _, header := range found.headers {
				out.Srcs = appendUnique(out.Srcs, header)
			}
			out.TextualHdrs = append(out.TextualHdrs, found.textual...)
		}
		for _, dir := range found.directories {
			out.Includes = appendUnique(out.Includes, dir)
		}
	}
}
