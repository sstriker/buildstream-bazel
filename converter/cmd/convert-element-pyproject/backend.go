package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/manifest"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

//go:embed backend.py
var backendScript []byte

// backendReport is the output of backend.py.
type backendReport struct {
	Backend    string            `json:"backend"`
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	Requires   []string          `json:"requires"`
	Scripts    map[string]string `json:"scripts"`
	GUIScripts map[string]string `json:"gui_scripts"`
	Files      []installedFile   `json:"files"`
	Extensions []extension       `json:"extensions"`
	Libraries  []extension       `json:"libraries"`
	Cython     []cythonModule    `json:"cython"`
	Generated  []string          `json:"generated"`

	// PythonInclude is the directory of Python.h.
	PythonInclude string `json:"python_include"`

	// Unresolved are the requirements that no other element provides.
	Unresolved []string `json:"-"`
}

type installedFile struct {
	Path   string  `json:"path"`
	Source *string `json:"source"`
	Text   string  `json:"text"`
	Binary bool    `json:"binary"`
}

// extension is an extension, or a static library that extensions link to.
type extension struct {
	Name            string   `json:"name"`
	File            string   `json:"file"`
	Sources         []string `json:"sources"`
	Headers         []string `json:"headers"`
	IncludedSources []string `json:"included_sources"`
	IncludeDirs     []string `json:"include_dirs"`
	Defines         [][]any  `json:"defines"`
	Undefines       []string `json:"undefines"`
	Libraries       []string `json:"libraries"`
	CompileArgs     []string `json:"compile_args"`
	LinkArgs        []string `json:"link_args"`
	Objects         []string `json:"objects"`
}

// installedPath returns the path of an extension in the wheel.
func (e extension) installedPath() string {
	if i := strings.LastIndex(e.Name, "."); i >= 0 {
		return strings.ReplaceAll(e.Name[:i], ".", "/") + "/" + e.File
	}
	return e.File
}

type cythonModule struct {
	Source        string         `json:"source"`
	Output        string         `json:"output"`
	CPlus         bool           `json:"cplus"`
	LanguageLevel string         `json:"language_level"`
	Directives    map[string]any `json:"directives"`
	IncludePath   []string       `json:"include_path"`
}

// bundle tells about the wheel, in the format that convert-element-meson has
// for its bundles.
type bundle struct {
	// Placeholders are the empty files, by path in the wheel. Values are "library".
	Placeholders map[string]string `json:"placeholders"`

	// Needed and Generated are always empty: extensions don't link each other,
	// and no other element gets compiled with files that the backend generates.
	Needed    map[string][]string `json:"needed"`
	Generated map[string]string   `json:"generated"`
}

func newBundle(report *backendReport) bundle {
	b := bundle{map[string]string{}, map[string][]string{}, map[string]string{}}
	for _, e := range report.Extensions {
		b.Placeholders[e.installedPath()] = "library"
	}
	return b
}

func runBackend(a args) error {
	sources, err := walkSourceFiles(a.sourceRoot)
	if err != nil {
		return fmt.Errorf("walk source root: %w", err)
	}
	var imports *manifest.Resolver
	if a.importsManifest != "" {
		if imports, err = manifest.Load(a.importsManifest); err != nil {
			return err
		}
	}
	report, err := askBackend(a.python, a.sourceRoot, a.outWheelDir)
	if err != nil {
		return err
	}
	targets, err := lowerReport(report, sources, imports, a)
	if err != nil {
		return err
	}
	if a.probe {
		return nil
	}
	if a.outReport != "" {
		content, err := json.MarshalIndent(map[string]any{
			"bundle":     newBundle(report),
			"unresolved": sliceutil.SortedUnique(report.Unresolved),
		}, "", " ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(a.outReport, append(content, '\n'), 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(a.outBuild), 0o755); err != nil {
		return err
	}
	return os.WriteFile(a.outBuild, Emit(targets), 0o644)
}

func askBackend(python, sourceRoot, wheelDir string) (*backendReport, error) {
	dir, err := os.MkdirTemp("", "backend-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	script, output := filepath.Join(dir, "backend.py"), filepath.Join(dir, "report.json")
	if err := os.WriteFile(script, backendScript, 0o644); err != nil {
		return nil, err
	}
	// Like for `python -P -m build`, modules of the project aren't found.
	cmd := exec.Command(python, "-P", "-B", script, output)
	if wheelDir != "" {
		wheelDir, err := filepath.Abs(wheelDir)
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(wheelDir, 0o755); err != nil {
			return nil, err
		}
		cmd.Args = append(cmd.Args, wheelDir)
	}
	cmd.Dir = sourceRoot
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = io.MultiWriter(os.Stderr, &log), io.MultiWriter(os.Stderr, &log)
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		return nil, newFailure(unsupportedPyprojectBackend, "the build backend failed: %v: %s", err, lines[len(lines)-1])
	}
	content, err := os.ReadFile(output)
	if err != nil {
		return nil, err
	}
	report := &backendReport{}
	return report, json.Unmarshal(content, report)
}

// isExtra matches requirements that only apply if someone asks for more.
var isExtra = regexp.MustCompile(`;.*\bextra\s*==`)

func lowerReport(report *backendReport, sources []string, imports *manifest.Resolver, a args) ([]Target, error) {
	project := &Pyproject{Project: Project{
		Name:       report.Name,
		Version:    report.Version,
		Scripts:    report.Scripts,
		GUIScripts: report.GUIScripts,
	}}
	for _, requirement := range report.Requires {
		if !isExtra.MatchString(requirement) {
			project.Project.Dependencies = append(project.Project.Dependencies, requirement)
		}
	}
	layout, err := newWheelLayout(report, sliceSet(sources))
	if err != nil {
		return nil, err
	}
	extensions, err := layout.lowerExtensions(imports)
	if err != nil {
		return nil, err
	}
	elementName := a.elementName
	if elementName == "" {
		elementName = "python_" + normalizeDistName(report.Name)
	}
	targets, err := Lower(project, layout.sortedPackages(), LowerOptions{
		SourceFiles:         sources,
		Imports:             imports,
		ElementName:         elementName,
		AlwaysEmitEntryShim: a.alwaysEmitEntryShim,
		Backend:             report,
		ReadSource: func(rel string) ([]byte, error) {
			return os.ReadFile(filepath.Join(a.sourceRoot, rel))
		},
	})
	return append(targets, extensions...), err
}

func sliceSet(items []string) map[string]bool {
	set := map[string]bool{}
	for _, item := range items {
		set[item] = true
	}
	return set
}

// wheelLayout maps what gets installed to files of the project.
type wheelLayout struct {
	report   *backendReport
	sources  map[string]bool
	packages map[string]*Package
	roots    map[string]string // of directories in the wheel
	files    []Target
}

func newWheelLayout(report *backendReport, sources map[string]bool) (*wheelLayout, error) {
	l := &wheelLayout{report: report, sources: sources, packages: map[string]*Package{}, roots: map[string]string{}}
	for _, file := range report.Files {
		if file.Source == nil {
			continue
		}
		if root, ok := strings.CutSuffix("/"+*file.Source, "/"+file.Path); ok {
			l.roots[path.Dir(file.Path)] = path.Clean("." + root)
		}
	}
	for _, file := range report.Files {
		source := l.inProject(file.Path)
		switch {
		case file.Source != nil && *file.Source == source:
		case slices.Contains(report.Generated, source):
			// Extensions need it as well, so lowerCython has the rule.
		case file.Binary:
			return nil, newFailure(unsupportedPyprojectCExtension, "the backend %s creates %s itself", report.Backend, file.Path)
		case file.Source != nil:
			l.files = append(l.files, Target{
				Name: "install_" + ruleName(source), Kind: KindGenrule,
				Srcs: []string{*file.Source}, Outs: []string{source}, Text: "cp $< $@",
			})
		default:
			l.files = append(l.files, Target{Name: "generate_" + ruleName(source), Kind: KindFile, Outs: []string{source}, Text: file.Text})
		}
		l.add(file.Path, source)
	}
	return l, nil
}

// inProject returns where the project has a file, or would have it.
func (l *wheelLayout) inProject(installed string) string {
	for dir := path.Dir(installed); ; dir = path.Dir(dir) {
		if root, ok := l.roots[dir]; ok {
			return path.Join(root, installed)
		}
		if dir == "." {
			break
		}
	}
	// Many projects have a directory src, of which all packages are.
	roots := slices.Sorted(maps.Values(l.roots))
	if len(roots) > 0 && roots[0] == roots[len(roots)-1] {
		return path.Join(roots[0], installed)
	}
	return installed
}

// add assigns a file to the package of its directory. Modules that aren't in a
// package are like one of their own.
func (l *wheelLayout) add(installed, source string) {
	dir, base := path.Split(installed)
	dir = strings.TrimSuffix(dir, "/")
	ext := path.Ext(base)
	name := strings.ReplaceAll(dir, "/", ".")
	if dir == "" {
		name, _, _ = strings.Cut(base, ".")
	}
	pkg := l.packages[name]
	if pkg == nil {
		root := path.Clean(strings.TrimSuffix("/"+source, "/"+installed))
		root = strings.TrimPrefix(root, "/")
		if root == "" {
			root = "."
		}
		pkg = &Package{Name: name, ImportRoot: root, Dir: path.Join(root, dir)}
		l.packages[name] = pkg
	}
	switch ext {
	case ".py":
		pkg.Sources = append(pkg.Sources, source)
		pkg.HasMain = pkg.HasMain || dir != "" && base == "__main__.py"
	case ".pyi":
		pkg.PyiSources = append(pkg.PyiSources, source)
	default:
		pkg.Data = append(pkg.Data, source)
	}
}

func (l *wheelLayout) sortedPackages() []Package {
	var result []Package
	for _, name := range slices.Sorted(maps.Keys(l.packages)) {
		result = append(result, *l.packages[name])
	}
	return result
}

var notInRuleNames = regexp.MustCompile(`[^a-zA-Z0-9_.+-]+`)

func ruleName(name string) string { return notInRuleNames.ReplaceAllString(name, "_") }

// lowerExtensions returns the rules for extensions, and adds these to the
// packages. The other generated files come first.
func (l *wheelLayout) lowerExtensions(imports *manifest.Resolver) ([]Target, error) {
	result := l.files
	generators, err := l.lowerCython()
	if err != nil {
		return nil, err
	}
	result = append(result, generators...)
	libraries := map[string]string{}
	for _, e := range l.report.Libraries {
		target := Target{Name: "library_" + ruleName(e.Name), Kind: KindLibrary}
		result = append(result, l.compiled(e, &target, nil, imports)...)
		result = append(result, target)
		libraries[e.Name] = ":" + target.Name
	}
	for _, e := range l.report.Extensions {
		if len(e.Objects) > 0 {
			return nil, newFailure(unsupportedPyprojectCExtension, "extension %s has objects that the backend creates: %s", e.Name, strings.Join(e.Objects, " "))
		}
		installed := e.installedPath()
		output := l.inProject(installed)
		target := Target{
			Name:       output,
			Kind:       KindExtension,
			Visibility: []string{"//visibility:public"},
		}
		result = append(result, l.compiled(e, &target, libraries, imports)...)
		result = append(result, target)
		l.add(installed, output)
	}
	return result, nil
}

// compiled sets what a target gets compiled from and how, given the labels of
// the project's own libraries. It returns any other rules that this needs.
func (l *wheelLayout) compiled(e extension, target *Target, libraries map[string]string, imports *manifest.Resolver) []Target {
	var result []Target
	target.Srcs = sliceutil.SortedUnique(slices.Concat(e.Sources, e.Headers))
	if len(e.IncludedSources) > 0 {
		included := Target{Name: "included_by_" + ruleName(target.Name), Kind: KindIncluded, Srcs: e.IncludedSources}
		target.Deps = append(target.Deps, ":"+included.Name)
		result = append(result, included)
	}
	target.Extension = lowerFlags(e, l.report.PythonInclude, &target.Deps, libraries, imports)
	target.Extension.Includes = unique(append(target.Extension.Includes, l.besideGenerated(e)...))
	return result
}

// besideGenerated returns the directories to search for headers that sources
// find by their own directory. Those that get generated end up in another one.
func (l *wheelLayout) besideGenerated(e extension) []string {
	var result []string
	for _, source := range e.Sources {
		if !slices.Contains(l.report.Generated, source) {
			continue
		}
		dir := path.Dir(source)
		for _, header := range e.Headers {
			// Given a sibling of the directory, ../sibling/header.h refers to itself.
			beside := path.Dir(header)
			if beside == dir || dir != "." && beside != "." && path.Dir(beside) == path.Dir(dir) {
				result = append(result, beside)
			}
		}
	}
	return result
}

func lowerFlags(e extension, pythonInclude string, deps *[]string, libraries map[string]string, imports *manifest.Resolver) *extensionFlags {
	flags := &extensionFlags{}
	include := func(dir string) {
		if !filepath.IsAbs(dir) {
			flags.Includes = append(flags.Includes, dir)
		} else if label := imports.UmbrellaForIncludeDir(dir); label != "" {
			*deps = append(*deps, label)
		} else if dir == pythonInclude {
			*deps = append(*deps, "@rules_python//python/cc:current_py_cc_headers")
		}
	}
	for _, dir := range e.IncludeDirs {
		include(dir)
	}
	for _, define := range e.Defines {
		value := fmt.Sprint(define[0])
		if len(define) > 1 && define[1] != nil {
			value += "=" + fmt.Sprint(define[1])
		}
		flags.LocalDefines = append(flags.LocalDefines, escapeWord(value))
	}
	for _, name := range e.Undefines {
		flags.Copts = append(flags.Copts, "-U"+name)
	}
	for _, arg := range e.CompileArgs {
		if dir, ok := strings.CutPrefix(arg, "-I"); ok && dir != "" {
			include(dir)
		} else if !strings.HasPrefix(arg, "-flto") {
			flags.Copts = append(flags.Copts, escapeWord(arg))
		}
	}
	library := func(name string) {
		if label := libraries[name]; label != "" {
			*deps = append(*deps, label)
		} else if export := imports.LookupLinkLibrary(name); export != nil {
			*deps = append(*deps, export.BazelLabel)
		} else {
			flags.Linkopts = append(flags.Linkopts, "-l"+name)
		}
	}
	for _, name := range e.Libraries {
		library(name)
	}
	for _, arg := range e.LinkArgs {
		if name, ok := strings.CutPrefix(arg, "-l"); ok {
			library(name)
		} else if !strings.HasPrefix(arg, "-L") && !strings.HasPrefix(arg, "-Wl,-rpath") && !strings.HasPrefix(arg, "-flto") {
			flags.Linkopts = append(flags.Linkopts, escapeWord(arg))
		}
	}
	flags.Includes = unique(flags.Includes)
	*deps = sliceutil.SortedUnique(*deps)
	return flags
}

func unique(items []string) []string {
	seen := map[string]bool{}
	return slices.DeleteFunc(slices.Clone(items), func(item string) bool {
		known := seen[item]
		seen[item] = true
		return known
	})
}

// escapeWord protects a word from what Bazel does with flags: splitting them
// like a shell, and expanding variables.
func escapeWord(word string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, `'`, `\'`, " ", `\ `, "$", "$$").Replace(word)
}

// lowerCython returns the rules for sources that Cython generates.
func (l *wheelLayout) lowerCython() ([]Target, error) {
	modules := map[string]cythonModule{}
	for _, module := range l.report.Cython {
		modules[module.Output] = module
	}
	var result []Target
	for _, output := range l.report.Generated {
		module, ok := modules[output]
		if !ok {
			source := l.cythonSource(strings.TrimSuffix(output, path.Ext(output)))
			if source == "" {
				return nil, newFailure(unsupportedPyprojectCExtension, "the backend creates %s in an unknown way", output)
			}
			module = cythonModule{Source: source, Output: output, CPlus: path.Ext(output) != ".c"}
		}
		if !l.sources[module.Source] {
			return nil, newFailure(unsupportedPyprojectCExtension, "the backend creates %s from %s, which it creates as well", output, module.Source)
		}
		command := []string{"cython"}
		if module.CPlus {
			command = append(command, "--cplus")
		}
		if strings.HasPrefix(module.LanguageLevel, "3") {
			command = append(command, "-3")
		} else if strings.HasPrefix(module.LanguageLevel, "2") {
			command = append(command, "-2")
		}
		for _, name := range slices.Sorted(maps.Keys(module.Directives)) {
			value := fmt.Sprint(module.Directives[name])
			switch module.Directives[name] {
			case true:
				value = "True"
			case false:
				value = "False"
			}
			command = append(command, "-X", name+"="+value)
		}
		// Modules find each other by path, given the directory of this file.
		root := path.Dir(module.Source)
		for l.sources[path.Join(root, "__init__.py")] || l.sources[path.Join(root, "__init__.pxd")] {
			root = path.Dir(root)
		}
		for _, dir := range module.IncludePath {
			if !filepath.IsAbs(dir) {
				command = append(command, "-I", `"$$(dirname $(execpath `+module.Source+`))/`+relativeTo(path.Dir(module.Source), dir)+`"`)
			}
		}
		command = append(command, "$(execpath "+module.Source+")", "-o", "$@")
		result = append(result, Target{
			Name: "cython_" + ruleName(output), Kind: KindGenrule,
			Srcs: l.cythonInputs(root, module.Source), Outs: []string{output}, Text: strings.Join(command, " "),
		})
	}
	return result, nil
}

// cythonSource returns the module that a file gets generated from, given its
// path without extension. Cython isn't always run by the same process, or in
// the directory of the project.
func (l *wheelLayout) cythonSource(output string) string {
	for _, ext := range []string{".pyx", ".py"} {
		if l.sources[output+ext] {
			return output + ext
		}
		var found []string
		for source := range l.sources {
			if strings.HasSuffix(source, "/"+output+ext) {
				found = append(found, source)
			}
		}
		if len(found) == 1 {
			return found[0]
		}
	}
	return ""
}

func relativeTo(base, target string) string {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return target
	}
	return rel
}

// cythonInputs returns the files that a module may import, include or be
// augmented by.
func (l *wheelLayout) cythonInputs(root, source string) []string {
	result := []string{source}
	for file := range l.sources {
		if root != "." && !strings.HasPrefix(file, root+"/") {
			continue
		}
		switch path.Ext(file) {
		case ".pxd", ".pxi", ".pyx":
			result = append(result, file)
		case ".py":
			if path.Base(file) == "__init__.py" || strings.TrimSuffix(file, ".py") == strings.TrimSuffix(source, path.Ext(source)) {
				result = append(result, file)
			}
		}
	}
	return sliceutil.SortedUnique(result)
}

func emitExtension(b *bytes.Buffer, t Target) {
	fmt.Fprintf(b, "cc_binary(\n    name = %q,\n", t.Name)
	writeList(b, "srcs", t.Srcs)
	writeList(b, "copts", t.Extension.Copts)
	writeList(b, "includes", t.Extension.Includes)
	writeList(b, "linkopts", t.Extension.Linkopts)
	b.WriteString("    linkshared = True,\n")
	writeList(b, "local_defines", t.Extension.LocalDefines)
	writeList(b, "deps", t.Deps)
	writeList(b, "visibility", t.Visibility)
	b.WriteString(")\n")
}

func emitLibrary(b *bytes.Buffer, t Target) {
	fmt.Fprintf(b, "cc_library(\n    name = %q,\n", t.Name)
	writeList(b, "srcs", t.Srcs)
	writeList(b, "copts", t.Extension.Copts)
	writeList(b, "includes", t.Extension.Includes)
	b.WriteString("    linkstatic = True,\n")
	writeList(b, "local_defines", t.Extension.LocalDefines)
	b.WriteString("    visibility = [\"//visibility:private\"],\n")
	writeList(b, "deps", t.Deps)
	b.WriteString(")\n")
}

func emitIncluded(b *bytes.Buffer, t Target) {
	fmt.Fprintf(b, "cc_library(\n    name = %q,\n", t.Name)
	writeList(b, "textual_hdrs", t.Srcs)
	b.WriteString("    visibility = [\"//visibility:private\"],\n)\n")
}

func emitGenrule(b *bytes.Buffer, t Target) {
	fmt.Fprintf(b, "genrule(\n    name = %q,\n", t.Name)
	writeList(b, "srcs", t.Srcs)
	writeList(b, "outs", t.Outs)
	fmt.Fprintf(b, "    cmd = %q,\n)\n", t.Text)
}

func emitFile(b *bytes.Buffer, t Target) {
	fmt.Fprintf(b, "write_file(\n    name = %q,\n    out = %q,\n", t.Name, t.Outs[0])
	b.WriteString("    content = [\n")
	for _, line := range strings.Split(t.Text, "\n") {
		fmt.Fprintf(b, "        %q,\n", line)
	}
	b.WriteString("    ],\n    newline = \"unix\",\n)\n")
}
