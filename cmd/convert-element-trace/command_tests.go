package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/testrun"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
	"github.com/sstriker/buildstream-bazel/internal/testrules"
)

// Programs that Make runs as tests become cc_test(). What that can't express, such as scripts
// that run programs, or checks that one fails, becomes command_test(). That runs the same
// command of a recipe in a tree with the files and programs that it needs.

// commandTest is a command of a recipe that is such a test.
type commandTest struct {
	step *step
	// runs are how it runs programs of the project, for as far as a dry run tells.
	runs []testrun.Run
	// driver is the process of Automake's test-driver, if that runs it.
	driver *tracedProcess

	inputs, globs []string
	// programs maps the names of targets to paths.
	programs map[string]string
	// reason is why there can't be a rule.
	reason string
}

// findCommandTests determines these, and the rules to create files for them.
func (t *builtTree) findCommandTests() {
	if t.processes == nil || t.tests == nil {
		return
	}
	t.processes.findSimulated(t.tests)
	found := map[*step]*commandTest{}
	var order []*commandTest
	add := func(s *step) *commandTest {
		if found[s] == nil {
			found[s] = &commandTest{step: s, driver: testDriver(s.process)}
			order = append(order, found[s])
		}
		return found[s]
	}
	required := map[*commandTest]bool{}
	for _, r := range t.tests {
		if s := t.processes.stepOf(r); s != nil {
			test := add(s)
			test.runs = append(test.runs, r)
			required[test] = required[test] || r.Unsupported != ""
		}
	}
	for _, s := range t.processes.steps {
		if testDriver(s.process) != nil && found[s] == nil {
			required[add(s)] = true
		}
	}
	for i := 0; i < len(order); i++ {
		test := order[i]
		if !required[test] {
			continue
		}
		if test.driver == nil {
			// What uses what this writes is the actual test.
			if readers := t.processes.readers(test.step); len(readers) > 0 {
				for _, s := range readers {
					if !s.compiles() {
						required[add(s)] = true
					}
				}
				continue
			}
		}
		if err := t.prepare(test); err != nil {
			test.reason = err.Error()
		}
		t.commandTests = append(t.commandTests, test)
	}
}

// stepsOfCommandTests returns the steps that have a rule.
func (t *builtTree) stepsOfCommandTests() map[*step]bool {
	result := map[*step]bool{}
	for _, test := range t.commandTests {
		if test.reason == "" {
			result[test.step] = true
		}
	}
	return result
}

// stepOf returns the step that a test is a part of, if that is known.
func (t *builtTree) stepOf(r testrun.Run) *step {
	if t.processes == nil {
		return nil
	}
	return t.processes.stepOf(r)
}

func (p *processes) stepOf(r testrun.Run) *step {
	for _, process := range slices.Backward(p.all) {
		if process.Process == r.Process && process.Program != "" && process.step != nil {
			return process.step
		}
	}
	return nil
}

// findSimulated determines which files aren't what they would be because programs of the
// project didn't run.
func (p *processes) findSimulated(tests []testrun.Run) {
	p.simulated = map[string]bool{}
	simulated := map[*step]bool{}
	for _, r := range tests {
		simulated[p.stepOf(r)] = true
	}
	for _, a := range p.accesses {
		s := a.process.step
		if s == nil {
			continue
		}
		switch a.Kind {
		case "read":
			simulated[s] = simulated[s] || p.simulated[a.Path]
		case "write", "update":
			p.simulated[a.Path] = simulated[s]
		}
	}
}

// lacks returns whether a file needs a rule, as a dry run doesn't give it the right contents.
func (p *processes) lacks(name string) bool {
	return p.tainted[name] || p.simulated[name]
}

func (s *step) compiles() bool {
	return slices.ContainsFunc(s.accesses, func(a access) bool { return a.process.compiles })
}

// readers returns the other steps that read what a step wrote.
func (p *processes) readers(s *step) []*step {
	var result []*step
	written := map[string]bool{}
	for _, a := range s.accesses {
		if a.Kind == "write" || a.Kind == "update" {
			written[a.Path] = true
		}
	}
	for _, a := range p.accesses {
		if !written[a.Path] || a.Kind != "read" || a.process.step == nil || a.process.step == s || slices.Contains(result, a.process.step) {
			continue
		}
		if v := p.before(a.Path, a.Order); v != nil && v.step == s {
			result = append(result, a.process.step)
		}
	}
	return result
}

// testDriver returns the process of Automake's test-driver, which runs a single test.
func testDriver(p *tracedProcess) *tracedProcess {
	if slices.ContainsFunc(p.Arguments[:min(2, len(p.Arguments))], func(a string) bool { return path.Base(a) == "test-driver" }) {
		return p
	}
	for _, c := range p.children {
		if driver := testDriver(c); driver != nil {
			return driver
		}
	}
	return nil
}

// prepare determines what a test uses.
func (t *builtTree) prepare(test *commandTest) error {
	p := t.processes
	test.programs = map[string]string{}
	written := map[string]bool{}
	for _, a := range p.relevant(test.step.process) {
		switch a.Kind {
		case "write", "remove":
			written[a.Path] = true
			continue
		case "execute":
			test.addProgram(a.Path, p.programs[a.Path])
			continue
		case "list":
			if !written[a.Path] {
				test.globs = append(test.globs, a.Path)
			}
			continue
		}
		if written[a.Path] {
			continue
		}
		if a.Kind == "update" {
			written[a.Path] = true
		}
		if ok, err := p.isInput(test.step, a); err != nil {
			return err
		} else if ok {
			test.inputs = append(test.inputs, a.Path)
		}
	}
	for _, r := range test.runs {
		for _, name := range t.filesOfTest(r) {
			if !written[name] && !p.compiled[name] {
				test.inputs = append(test.inputs, name)
			}
		}
	}
	t.addScripts(test)
	test.inputs = sliceutil.SortedUnique(slices.DeleteFunc(test.inputs, func(name string) bool { return p.programs[name] != "" }))
	test.globs = testrules.Paths{Source: p.sources}.Patterns(test.globs)
	for _, name := range test.inputs {
		if p.lacks(name) {
			if _, err := p.rule(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// addProgram adds one by the path that others than Libtool use.
func (test *commandTest) addProgram(name, target string) {
	if wrapper := libtoolWrapper(name); wrapper != "" {
		name = wrapper
	}
	test.programs[target] = name
}

// isInput returns whether a step uses a file that the project or another step has for it.
func (p *processes) isInput(s *step, a access) (bool, error) {
	v := p.before(a.Path, a.Order)
	if v != nil && (v.step == s || v.removed) || p.programs[a.Path] != "" {
		return false, nil
	}
	if p.compiled[a.Path] {
		return false, fmt.Errorf("it uses %s, which is compiled code", a.Path)
	}
	info, err := os.Stat(filepath.Join(p.tree.root, a.Path))
	if v == nil && !p.last(a.Path, v) {
		// The step may be what creates it.
		if _, err := os.Lstat(filepath.Join(p.sources, a.Path)); err != nil || p.sources == "" {
			return false, nil
		}
	}
	if !p.last(a.Path, v) {
		return false, fmt.Errorf("it uses %s, which changes later on", a.Path)
	}
	return err == nil && info.Mode().IsRegular(), nil
}

// ofAutomake matches variables that it has for commands that run tests.
var ofAutomake = regexp.MustCompile(`^(TEST_LOGS|TEST_SUITE_LOG|TRS_FILES|am__\w+)$`)

var words = regexp.MustCompile(`[\w.+-]+`)

// addScripts adds what scripts may use in addition to what they did, as they can end early if
// programs don't write anything: other files of their directory and the current one, and
// programs that they mention.
func (t *builtTree) addScripts(test *commandTest) {
	p := t.processes
	programs := map[string]string{}
	for _, name := range sortedNames(p.programs) {
		if wrapper := libtoolWrapper(name); wrapper != "" {
			name = wrapper
		}
		programs[path.Base(name)] = name
	}
	if test.driver != nil {
		// The rule does what that would.
		test.inputs = slices.DeleteFunc(test.inputs, func(name string) bool { return path.Base(name) == "test-driver" })
	}
	scripts := map[string]bool{}
	var visit func(q *tracedProcess)
	visit = func(q *tracedProcess) {
		for _, a := range append([]string{q.Program}, q.Arguments[:min(2, len(q.Arguments))]...) {
			if name := p.relative(absolute(q.Directory, a)); slices.Contains(test.inputs, name) {
				scripts[name] = true
			}
		}
		for _, c := range q.children {
			visit(c)
		}
	}
	visit(test.step.process)
	for _, name := range test.inputs {
		if data, err := os.ReadFile(filepath.Join(t.root, name)); err == nil && bytes.HasPrefix(data, []byte("#!")) {
			scripts[name] = true
		}
	}
	for _, name := range sortedNames(scripts) {
		test.globs = append(test.globs, path.Dir(name))
		data, err := os.ReadFile(filepath.Join(t.root, name))
		if err != nil {
			continue
		}
		for _, word := range words.FindAllString(string(data), -1) {
			if program := programs[word]; program != "" {
				test.addProgram(program, p.programs[program])
			}
		}
	}
	if directory := test.directory(p); len(scripts) > 0 && directory != "." {
		test.globs = append(test.globs, directory)
	}
}

func (test *commandTest) directory(p *processes) string {
	process := test.step.process
	if test.driver != nil {
		process = test.driver
	}
	return p.relative(process.Directory)
}

// addCommandTests adds the rules. It returns what there can't be one for.
func (t *builtTree) addCommandTests(pkg *ir.Package) []refusal {
	names := map[string]bool{}
	for _, target := range pkg.Targets {
		names[target.Name] = true
	}
	var refused []refusal
	for _, test := range t.commandTests {
		name := t.nameOfTest(test)
		if test.reason != "" {
			refused = append(refused, refusal{Output: name, Reason: test.reason})
			continue
		}
		name = testrules.RuleName(name)
		if names[name] {
			name += "_test"
		}
		pkg.Targets = append(pkg.Targets, t.commandTestRule(test, testrules.Unused(name, names)))
	}
	return refused
}

func (t *builtTree) commandTestRule(test *commandTest, name string) ir.Target {
	p := t.processes
	rule := testrules.CommandTest{Programs: map[string]string{}, Globs: test.globs}
	process := test.step.process
	if test.driver != nil {
		process, rule.Skippable = test.driver, true
		end := slices.Index(process.Arguments, "--")
		rule.Command = joinArguments(process.Arguments[end+1:])
		i := slices.Index(process.Arguments[:max(end, 0)], "--expect-failure")
		rule.MustFail = i >= 0 && process.Arguments[i+1] == "yes"
	} else {
		rule.Command, rule.ExitOnError = shellCommand(process.Arguments)
	}
	rule.Directory = p.relative(process.Directory)
	rule.Env = maps.Clone(process.Environment)
	maps.DeleteFunc(rule.Env, func(name, _ string) bool {
		return name == testrun.Variable || ofAutomake.MatchString(name) || forCompilers.MatchString(name)
	})
	for target, output := range test.programs {
		rule.Programs[":"+target] = output
	}
	for _, name := range test.inputs {
		if p.lacks(name) {
			// Patterns only match sources.
			name = ":" + name
		}
		rule.Data = append(rule.Data, name)
	}
	if root := t.sourceRoot(); t.mentions(test, rule.Command, rule.Env, root) {
		rule.Root = root
	}
	return rule.Target(name)
}

func (t *builtTree) sourceRoot() string {
	if t.environment.SourceRoot != "" {
		return t.environment.SourceRoot
	}
	return t.root
}

// mentions returns whether the path of the tree is somewhere in what a test uses.
func (t *builtTree) mentions(test *commandTest, command string, environment map[string]string, root string) bool {
	if strings.Contains(command, root) {
		return true
	}
	for _, value := range environment {
		if strings.Contains(value, root) {
			return true
		}
	}
	return slices.ContainsFunc(test.inputs, func(name string) bool {
		data, err := os.ReadFile(filepath.Join(t.root, name))
		return err == nil && bytes.Contains(data, []byte(root))
	})
}

// shellCommand returns what a shell needs to run to do the same as a command, and whether
// that has to end if something fails.
func shellCommand(arguments []string) (command string, strict bool) {
	if len(arguments) == 3 && path.Base(arguments[0]) == "sh" && (arguments[1] == "-c" || arguments[1] == "-ec") {
		return arguments[2], arguments[1] == "-ec"
	}
	return joinArguments(arguments), false
}

func joinArguments(arguments []string) string {
	quoted := make([]string, 0, len(arguments))
	for _, a := range arguments {
		quoted = append(quoted, shellQuote(a))
	}
	return strings.Join(quoted, " ")
}

// nameOfTest returns what to call it: the name that the build system has for it, or that of
// its script or program.
func (t *builtTree) nameOfTest(test *commandTest) string {
	if test.driver != nil {
		if i := slices.Index(test.driver.Arguments, "--test-name"); i >= 0 && i+1 < len(test.driver.Arguments) {
			return strings.TrimSuffix(path.Base(test.driver.Arguments[i+1]), ".sh")
		}
	}
	candidates := slices.DeleteFunc(slices.Clone(test.inputs), func(name string) bool { return path.Ext(name) != ".sh" })
	for _, name := range candidates {
		if slices.ContainsFunc(test.step.accesses, func(a access) bool { return a.Path == name }) {
			return strings.TrimSuffix(path.Base(name), ".sh")
		}
	}
	for _, r := range test.runs {
		if output := t.testOutput(r); output != "" {
			return path.Base(output)
		}
	}
	if len(test.step.process.Arguments) > 1 {
		return "test_" + path.Base(strings.Fields(test.step.process.Arguments[1] + " x")[0])
	}
	return "test"
}
