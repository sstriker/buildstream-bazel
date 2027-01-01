package main

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
	"github.com/sstriker/buildstream-bazel/internal/testrules"
)

// convertWithTests also converts tests, if the options have what a dry run of these found out.
func (t *builtTree) convertWithTests(trace []byte, options processOptions) (*ir.Package, error) {
	if options.tests == "" {
		return t.convert(trace), nil
	}
	var err error
	if t.tests, err = bstbuild.ReadLines[testrun.Run](options.tests); err != nil {
		return nil, err
	}
	pkg := t.convert(trace)
	refused := t.addTests(pkg, options.sources)
	if options.outTests == "" {
		return pkg, nil
	}
	return pkg, writeJSON(options.outTests, append([]refusal{}, refused...))
}

// addTests has programs that the project runs as tests become ones for Bazel, given the path of
// the sources. It returns which ones can't.
func (t *builtTree) addTests(pkg *ir.Package, sources string) []refusal {
	paths := testrules.Paths{Source: sources, Build: sources, Outputs: map[string]string{}}
	programs := t.testPrograms(pkg)
	keep := map[string]bool{}
	for output, name := range programs {
		paths.Outputs[output], keep[name] = ":"+name, true
	}
	labels := map[string]string{}
	if t.processes != nil {
		t.processes.addOutputs(labels)
	}
	for _, name := range t.usedByTests(sources) {
		if label, ok := labels[name]; ok {
			paths.Outputs[name] = strings.TrimPrefix(label, "//")
		} else if t.processes == nil || !t.processes.tainted[name] {
			paths.Outputs[name] = name
		}
	}
	var tests []testrules.Test
	var refused []refusal
	seen := map[string]bool{}
	commands := t.stepsOfCommandTests()
	for _, r := range t.tests {
		output := t.testOutput(r)
		if output == "" {
			continue
		}
		if s := t.stepOf(r); s != nil && (commands[s] || r.Unsupported != "") {
			// There is a rule or refusal for the whole command.
			continue
		}
		program := programs[output]
		if r.OnlyTest {
			delete(keep, program)
		}
		test, reason := t.test(r, program, sources, paths)
		if reason == "" {
			tests = append(tests, test)
		} else if key := output + reason; !seen[key] {
			seen[key] = true
			refused = append(refused, refusal{Output: output, Reason: reason})
		}
	}
	for _, test := range t.commandTests {
		for name := range test.programs {
			keep[name] = true
		}
	}
	testrules.Add(pkg, tests, paths, keep)
	return append(refused, t.addCommandTests(pkg)...)
}

// testPrograms maps the paths of programs to the names of their targets.
func (t *builtTree) testPrograms(pkg *ir.Package) map[string]string {
	kinds := map[string]ir.Kind{}
	for _, target := range pkg.Targets {
		kinds[target.Name] = target.Kind
	}
	programs := map[string]string{}
	for _, m := range t.converted {
		output, ok := t.relative(m.link.out)
		if !ok || kinds[m.name] != ir.KindCCBinary {
			continue
		}
		programs[output] = m.name
		if wrapper := libtoolWrapper(output); wrapper != "" {
			programs[wrapper] = m.name
		}
	}
	return programs
}

// testOutput returns the path of the program that a test runs, or nothing if that isn't of this tree.
func (t *builtTree) testOutput(r testrun.Run) string {
	output, _ := t.relative(r.Program)
	directory, base := filepath.Split(output)
	// What Libtool links again before it runs that.
	return directory + strings.TrimPrefix(base, "lt-")
}

// test returns what a rule needs to run a program in the same way, or why there can't be one.
func (t *builtTree) test(r testrun.Run, program, sources string, paths testrules.Paths) (testrules.Test, string) {
	if r.Unsupported != "" {
		return testrules.Test{}, r.Unsupported
	}
	if program == "" {
		return testrules.Test{}, "there is no target for the program"
	}
	test := testrules.Test{Name: r.Name, Program: program, Env: map[string]string{}}
	if test.Name == "" {
		test.Name = filepath.Base(t.testOutput(r))
	}
	for _, a := range r.Args {
		test.Args = append(test.Args, t.pathInTest(a, r.Directory, sources))
	}
	for name, value := range r.Environment {
		if isDirectoryVariable(name) && value != "" && !filepath.IsAbs(value) {
			value = filepath.Join(r.Directory, value)
		}
		test.Env[name] = t.pathInTest(value, r.Directory, sources)
	}
	for _, name := range t.filesOfTest(r) {
		if label := paths.Outputs[name]; label != "" {
			test.Data = append(test.Data, label)
		} else if isGenerated(sources, name) {
			return testrules.Test{}, "there is no rule for " + name
		} else {
			test.Data = append(test.Data, name)
		}
	}
	return test, ""
}

// usedByTests returns the files that tests refer to and the build creates.
func (t *builtTree) usedByTests(sources string) []string {
	var result []string
	for _, r := range t.tests {
		if r.Unsupported != "" {
			continue
		}
		for _, name := range t.filesOfTest(r) {
			if isGenerated(sources, name) {
				result = append(result, name)
			}
		}
	}
	return sliceutil.SortedUnique(result)
}

func isGenerated(sources, name string) bool {
	_, err := os.Lstat(filepath.Join(sources, name))
	return err != nil
}

// filesOfTest returns the files that arguments and variables have the path of, other than
// programs of the project.
func (t *builtTree) filesOfTest(r testrun.Run) []string {
	var result []string
	for _, value := range append(slices.Collect(maps.Values(r.Environment)), r.Args...) {
		for _, part := range strings.Split(value, ":") {
			_, _, files := t.resolve(part, r.Directory)
			result = append(result, files...)
		}
	}
	return sliceutil.SortedUnique(slices.DeleteFunc(result, t.isLinked))
}

// isLinked returns whether a file is what the build links.
func (t *builtTree) isLinked(name string) bool {
	return t.processes != nil && t.processes.compiled[name] || slices.ContainsFunc(t.converted, func(m *module) bool {
		output, _ := t.relative(m.link.out)
		return output == name || libtoolWrapper(output) == name
	})
}

// resolve finds what a relative or absolute path refers to, which can follow an option. That
// is a file, a directory, or what several files have in common, such as "magic" for magic.mgc.
func (t *builtTree) resolve(value, directory string) (option, name string, files []string) {
	option, name, ok := strings.Cut(value, "=")
	if ok {
		option += "="
	} else {
		option, name = "", value
	}
	if name == "" || strings.HasPrefix(name, "-") {
		return "", "", nil
	}
	isPath := strings.Contains(name, "/")
	if !filepath.IsAbs(name) {
		name = filepath.Join(directory, name)
	}
	rel, ok := t.relative(name)
	if !ok {
		return "", "", nil
	}
	full := filepath.Join(t.root, rel)
	info, err := os.Stat(full)
	switch {
	case err == nil && info.Mode().IsRegular():
		return option, name, []string{rel}
	case err == nil && isPath:
		return option, name, nil
	case err != nil && isPath:
		entries, _ := os.ReadDir(filepath.Dir(full))
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), filepath.Base(full)+".") && entry.Type().IsRegular() {
				files = append(files, path.Join(path.Dir(rel), entry.Name()))
			}
		}
		if len(files) > 0 {
			return option, name, files
		}
	}
	return "", "", nil
}

// isDirectoryVariable is whether a variable has one, such as srcdir, which can be "." too.
func isDirectoryVariable(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, "dir") || strings.HasSuffix(name, "directory")
}

// pathInTest returns an argument with paths of the build replaced by those of sources. If it
// is a relative path, an option with one or a list of these, that becomes absolute.
func (t *builtTree) pathInTest(value, directory, sources string) string {
	parts := strings.Split(value, ":")
	for i, part := range parts {
		if option, name, _ := t.resolve(part, directory); name != "" {
			parts[i] = option + name
		}
	}
	value = strings.Join(parts, ":")
	root := t.environment.SourceRoot
	if root == "" {
		root = t.root
	}
	return strings.ReplaceAll(value, root, sources)
}
