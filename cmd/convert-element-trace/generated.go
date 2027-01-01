package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// Files that the build generated are part of the tree, so rules refer to those
// like to any other source. That doesn't work for ones that depend on the output
// of a tool that compiler-stand-in took the place of. These get a rule instead,
// which runs the same commands: the ones of a recipe of make, as a whole. That
// includes any scripts that the tool is run by, and what processes its output.
//
// Which files these need, and which ones they create, is what build-tracer
// recorded with --out-processes.

// tracedProcess is a line of that. See the type process of build-tracer.
type tracedProcess struct {
	ID          int               `json:"id"`
	Parent      int               `json:"parent"`
	Process     int               `json:"pid"`
	Replaces    bool              `json:"replaces"`
	Directory   string            `json:"cwd"`
	Program     string            `json:"program"`
	Arguments   []string          `json:"argv"`
	Environment map[string]string `json:"environment"`
	Files       []tracedAccess    `json:"files"`
	Start       int64             `json:"start"`
	End         int64             `json:"end"`
	Processor   int64             `json:"processor"`

	children []*tracedProcess
	parent   *tracedProcess
	// step is the one that this is a part of, if any.
	step *step
	// compiles is whether it is a compiler, or something that this runs.
	compiles bool
	// inputs are the sources that a stand-in for this didn't need. It is nil
	// if there was none.
	inputs []string
}

type tracedAccess struct {
	Order int64  `json:"order"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
}

// access is a tracedAccess with the process that performed it.
type access struct {
	tracedAccess
	process *tracedProcess
}

// step is a command of a recipe, with everything that it runs.
type step struct {
	process  *tracedProcess
	accesses []access
	// tainted is whether its output isn't what an actual build has.
	tainted bool
}

// version is what a file has from some point on.
type version struct {
	order int64
	// step is what wrote it, or nil if that isn't known.
	step    *step
	removed bool
}

// processes is what a build did to the files of the tree.
type processes struct {
	tree     *builtTree
	all      []*tracedProcess
	steps    []*step
	accesses []access
	versions map[string][]version
	// tainted has the files that depend on the output of a stand-in.
	tainted map[string]bool
	// simulated has those that depend on a program that a test runs.
	simulated map[string]bool
	// outsiders are tainted files that something else than a step read.
	outsiders map[string]bool
	// programs maps the paths of programs to their targets.
	programs map[string]string
	// compiled has other files with compiled code.
	compiled map[string]bool
	rules    map[*step]*generatingRule
	// sources is where the files are that the build didn't create, if known.
	sources string
}

// generatingRule runs steps to create files.
type generatingRule struct {
	steps    []*step
	inputs   []string
	programs []string
	outputs  []string
	err      error
}

// loadProcesses reads the files that build-tracer wrote, one for each command that
// got traced, and the list of compiler-stand-in.
func (t *builtTree) loadProcesses(paths []string, standIns, sources string) error {
	p := &processes{tree: t, sources: sources, versions: map[string][]version{}, tainted: map[string]bool{}, outsiders: map[string]bool{}, rules: map[*step]*generatingRule{}}
	var offset int64
	for _, name := range paths {
		next := offset
		byID := map[int]*tracedProcess{}
		err := eachLine(name, func(line []byte) error {
			process := &tracedProcess{}
			if err := json.Unmarshal(line, process); err != nil {
				return err
			}
			byID[process.ID] = process
			p.all = append(p.all, process)
			if process.parent = byID[process.Parent]; process.parent != nil {
				process.parent.children = append(process.parent.children, process)
			}
			for i := range process.Files {
				if process.Files[i].Kind == "inspect" {
					// The program that it stands in for would do so.
					process.Files[i].Kind = "read"
				}
				process.Files[i].Order += offset
				next = max(next, process.Files[i].Order)
			}
			return nil
		})
		if err != nil {
			return err
		}
		offset = next
	}
	type key struct {
		pid       int
		arguments string
	}
	replaced := map[key][]string{}
	err := eachLine(standIns, func(line []byte) error {
		var s struct {
			Process   int      `json:"pid"`
			Arguments []string `json:"argv"`
			Inputs    []string `json:"inputs"`
		}
		if err := json.Unmarshal(line, &s); err != nil {
			return err
		}
		replaced[key{s.Process, strings.Join(s.Arguments, "\x00")}] = append([]string{}, s.Inputs...)
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, process := range p.all {
		process.inputs = replaced[key{process.Process, strings.Join(process.Arguments, "\x00")}]
	}
	t.processes = p
	return nil
}

func eachLine(name string, function func([]byte) error) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) == 0 {
			break
		}
		if err := function(line); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if err != nil {
			break
		}
	}
	return nil
}

func isBuildTool(program string) bool {
	switch filepath.Base(program) {
	case "make", "gmake", "ninja", "samu":
		return true
	}
	return false
}

// starter returns the program that started a process.
func (p *tracedProcess) starter() *tracedProcess {
	for p = p.parent; p != nil && p.Program == ""; p = p.parent {
	}
	return p
}

func (p *tracedProcess) runsBuildTool() bool {
	return isBuildTool(p.Program) || slices.ContainsFunc(p.children, (*tracedProcess).runsBuildTool)
}

// analyze determines the steps, and which files depend on a stand-in.
func (p *processes) analyze(commands *recordedCommands, programs map[string]string) {
	p.programs, p.compiled = programs, map[string]bool{}
	for _, byPath := range []map[string]*command{commands.compiles, commands.archives, commands.combined} {
		for out := range byPath {
			p.compiled[p.relative(out)] = true
		}
	}
	for _, c := range commands.links {
		p.compiled[p.relative(c.out)] = true
	}
	for _, process := range p.all {
		// Processes come after the one that started them.
		if process.parent != nil {
			process.step, process.compiles = process.parent.step, process.parent.compiles
		}
		process.compiles = process.compiles || process.Program != "" && isCompiler(filepath.Base(process.Program))
		if process.step == nil && process.Program != "" {
			if starter := process.starter(); starter != nil && isBuildTool(starter.Program) && !process.runsBuildTool() {
				process.step = &step{process: process}
				p.steps = append(p.steps, process.step)
			}
		}
		if process.inputs != nil && process.step != nil {
			process.step.tainted = true
		}
		for _, f := range process.Files {
			p.accesses = append(p.accesses, access{f, process})
		}
	}
	slices.SortFunc(p.accesses, func(a, b access) int { return int(a.Order - b.Order) })
	for _, a := range p.accesses {
		s := a.process.step
		if s != nil {
			s.accesses = append(s.accesses, a)
		}
		switch a.Kind {
		case "write", "update", "remove":
			p.versions[a.Path] = append(p.versions[a.Path], version{order: a.Order, step: s, removed: a.Kind == "remove"})
		}
	}
	for p.propagate() {
	}
}

// propagate marks what depends on something that is tainted. It returns whether
// there are steps for which this wasn't known.
func (p *processes) propagate() bool {
	changed := false
	clear(p.tainted)
	for _, a := range p.accesses {
		s := a.process.step
		switch a.Kind {
		case "read", "update":
			switch {
			case !p.tainted[a.Path], a.process.compiles:
				// Compiled code isn't an actual one in any case.
			case s == nil:
				if !copies(a.process.Program) {
					p.outsiders[a.Path] = true
				}
			case !s.tainted:
				s.tainted, changed = true, true
			}
		}
		switch a.Kind {
		case "write", "update":
			p.tainted[a.Path] = s != nil && s.tainted
		case "remove":
			delete(p.tainted, a.Path)
		}
	}
	return changed
}

// copies returns whether a program does the same for any contents.
func copies(program string) bool {
	switch filepath.Base(program) {
	case "bzip2", "chmod", "cp", "gzip", "install", "ln", "mv", "rm", "touch", "xz":
		return true
	}
	return false
}

func (p *processes) relative(path string) string {
	rel, _ := p.tree.relative(path)
	return rel
}

// before returns the version of a file that a step gets to see, or nil if that is
// the one that existed before any command ran.
func (p *processes) before(path string, order int64) *version {
	versions := p.versions[path]
	for i := len(versions) - 1; i >= 0; i-- {
		if versions[i].order < order {
			return &versions[i]
		}
	}
	return nil
}

// last returns whether a version is what the build left behind.
func (p *processes) last(path string, v *version) bool {
	versions := p.versions[path]
	if v == nil {
		return len(versions) == 0
	}
	return v.order == versions[len(versions)-1].order && !v.removed
}

// rule returns the one that creates a file. It fails if there is something about
// that which isn't known, or can't be repeated.
func (p *processes) rule(name string) (*generatingRule, error) {
	versions := p.versions[name]
	if len(versions) == 0 {
		return nil, fmt.Errorf("nothing creates %s", name)
	}
	s := versions[len(versions)-1].step
	if s == nil {
		return nil, fmt.Errorf("%s isn't created by a recipe of make", name)
	}
	if p.sources != "" {
		// Code would find that one instead.
		if _, err := os.Lstat(filepath.Join(p.sources, name)); err == nil {
			return nil, fmt.Errorf("%s is a source as well", name)
		}
	}
	if p.tree.altered[name] {
		return nil, fmt.Errorf("%s includes a file by its absolute path", name)
	}
	r, ok := p.rules[s]
	if !ok {
		r = &generatingRule{}
		// In case that there is a cycle.
		r.err = fmt.Errorf("%s depends on itself", name)
		p.rules[s] = r
		r.err = p.collect(r, s)
		r.inputs, r.programs = sliceutil.SortedUnique(r.inputs), sliceutil.SortedUnique(r.programs)
	}
	if r.err == nil && !slices.Contains(r.outputs, name) {
		r.outputs = append(r.outputs, name)
	}
	return r, r.err
}

// collect adds a step to a rule, preceded by the ones that create files that are
// gone by the time that the build is done.
func (p *processes) collect(r *generatingRule, s *step) error {
	if slices.Contains(r.steps, s) {
		return nil
	}
	written := map[string]bool{}
	for _, a := range p.relevant(s.process) {
		if a.Kind == "write" || a.Kind == "remove" {
			written[a.Path] = a.Kind == "write"
			continue
		}
		if a.Kind == "list" || written[a.Path] {
			continue
		}
		if a.Kind == "update" {
			written[a.Path] = true
		}
		if target, ok := p.programs[a.Path]; ok && a.Kind == "execute" {
			r.programs = append(r.programs, a.Path+"\x00"+target)
			continue
		}
		v := p.before(a.Path, a.Order)
		// A program that got executed is what stands for itself.
		if p.compiled[a.Path] {
			return fmt.Errorf("a command uses %s, which is compiled code", a.Path)
		}
		if !p.last(a.Path, v) {
			if v == nil || v.step == nil || v.removed {
				return fmt.Errorf("a command uses %s, which changes later on", a.Path)
			}
			if v.step == s {
				continue
			}
			if err := p.collect(r, v.step); err != nil {
				return err
			}
			continue
		}
		info, err := os.Stat(filepath.Join(p.tree.root, a.Path))
		if err != nil {
			return fmt.Errorf("a command uses %s, which no longer exists", a.Path)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if p.lacks(a.Path) {
			if _, err := p.rule(a.Path); err != nil {
				return err
			}
		}
		r.inputs = append(r.inputs, a.Path)
	}
	r.steps = append(r.steps, s)
	return nil
}

// relevant returns what a process and those that it started did, in order. This
// includes the execution of programs that are in the tree. It leaves out how
// compiler-stand-in and Libtool prepare a program of the project for that.
func (p *processes) relevant(process *tracedProcess) []access {
	var result []access
	var visit func(q *tracedProcess, prepares string)
	visit = func(q *tracedProcess, prepares string) {
		name := ""
		if q.Program != "" {
			name = p.relative(absolute(q.Directory, q.Program))
		}
		if prepares != "" && libtoolWrapper(name) == prepares {
			prepares = ""
		} else if _, ok := p.programs[name]; ok && name != "" && prepares == "" {
			order := int64(0)
			for _, r := range result {
				order = max(order, r.Order)
			}
			result = append(result, access{tracedAccess{Order: order, Path: name, Kind: "execute"}, q})
			if again := slices.IndexFunc(q.children, func(c *tracedProcess) bool { return c.Replaces && c.Program == q.Program }); again >= 0 {
				// It was a placeholder before.
				q = q.children[again]
			} else if slices.ContainsFunc(q.children, func(c *tracedProcess) bool {
				return c.Program != "" && libtoolWrapper(p.relative(absolute(c.Directory, c.Program))) == name
			}) {
				prepares = name
			}
		} else if info, err := os.Stat(filepath.Join(p.tree.root, name)); name != "" && err == nil && info.Mode().IsRegular() && prepares == "" {
			result = append(result, access{tracedAccess{Order: firstOrder(q), Path: name, Kind: "read"}, q})
		}
		if q.inputs != nil {
			result = append(result, p.passedPrograms(q)...)
		}
		if prepares == "" {
			for _, f := range q.Files {
				if !p.compiled[f.Path] || p.programs[name] == "" && libtoolWrapper(name) == "" {
					result = append(result, access{f, q})
				}
			}
		}
		for _, c := range q.children {
			visit(c, prepares)
		}
	}
	visit(process, "")
	slices.SortStableFunc(result, func(a, b access) int { return int(a.Order - b.Order) })
	return result
}

// passedPrograms returns those that a tool would run which a stand-in took the place of, as
// far as its arguments tell.
func (p *processes) passedPrograms(process *tracedProcess) []access {
	var result []access
	for _, argument := range process.Arguments[min(1, len(process.Arguments)):] {
		name := p.relative(absolute(process.Directory, argument))
		if name == "" {
			continue
		}
		for _, program := range sortedNames(p.programs) {
			if program != name && libtoolWrapper(program) != name {
				continue
			}
			result = append(result, access{tracedAccess{Order: firstOrder(process), Path: program, Kind: "execute"}, process})
			if program != name {
				result = append(result, access{tracedAccess{Order: firstOrder(process), Path: name, Kind: "read"}, process})
			}
		}
	}
	return result
}

func firstOrder(p *tracedProcess) int64 {
	if len(p.Files) > 0 {
		return p.Files[0].Order
	}
	for _, c := range p.children {
		if order := firstOrder(c); order > 0 {
			return order
		}
	}
	return 0
}

// libtoolWrapper returns the path of the script that runs a program which Libtool
// linked, or an empty string if the program isn't such a one.
func libtoolWrapper(name string) string {
	directory, base := path.Split(name)
	if directory, ok := strings.CutSuffix(directory, ".libs/"); ok {
		return path.Join(directory, strings.TrimPrefix(base, "lt-"))
	}
	return ""
}

// missing returns the sources that are needed because there is no rule to create a
// file, or an asterisk if all of them are.
func (p *processes) missing(name string) []string {
	seen := map[*step]bool{}
	var result []string
	var visit func(s *step)
	visit = func(s *step) {
		if s == nil || seen[s] {
			return
		}
		seen[s] = true
		for _, a := range s.accesses {
			result = append(result, a.process.inputs...)
			if v := p.before(a.Path, a.Order); a.Kind == "read" && v != nil && v.step != nil && v.step.tainted {
				visit(v.step)
			}
		}
	}
	for _, v := range p.versions[name] {
		visit(v.step)
	}
	if len(result) == 0 {
		return []string{"*"}
	}
	return result
}

// addRules adds the ones that create tainted files that targets use, or that are wanted. It returns the
// sources that are needed if that isn't possible for all of them.
func (p *processes) addRules(pkg *ir.Package) []string {
	p.dropTemporary(pkg)
	var needed []string
	for _, process := range p.all {
		if process.inputs != nil && process.step == nil {
			// There is no command to repeat.
			needed = append(needed, append([]string{}, process.inputs...)...)
			if len(process.inputs) == 0 {
				needed = append(needed, "*")
			}
		}
	}
	for _, name := range sortedNames(p.outsiders) {
		needed = append(needed, p.missing(name)...)
	}
	used := map[string]bool{}
	for _, target := range pkg.Targets {
		for _, name := range slices.Concat(target.Srcs, target.Hdrs, target.TextualHdrs) {
			if p.tainted[name] {
				used[name] = true
			}
		}
		for i, flag := range target.Copts {
			// These have the path of a source.
			file, specs := strings.CutPrefix(flag, "-specs=")
			if specs || i > 0 && (target.Copts[i-1] == "-include" || target.Copts[i-1] == "-imacros") {
				if name := strings.TrimPrefix(file, p.tree.packagePath+"/"); p.tainted[name] {
					needed = append(needed, p.missing(name)...)
				}
			}
		}
	}
	p.tree.findCommandTests()
	needed = append(needed, p.addWanted(used)...)
	for _, name := range sortedNames(used) {
		if _, err := p.rule(name); err != nil {
			fmt.Fprintf(os.Stderr, "convert-element-trace: no rule for %s: %v\n", name, err)
			needed = append(needed, p.missing(name)...)
		}
	}
	generated := map[string]bool{}
	for _, r := range p.rules {
		for _, name := range r.outputs {
			generated[name] = true
		}
	}
	if name := p.tree.expose(pkg, generated); name != "" {
		needed = append(needed, p.missing(name)...)
	}
	if len(needed) > 0 {
		return sliceutil.SortedUnique(needed)
	}
	names := map[string]bool{}
	for _, target := range pkg.Targets {
		names[target.Name] = true
	}
	var steps []*step
	for _, s := range p.steps {
		if r := p.rules[s]; r != nil && len(r.outputs) > 0 {
			steps = append(steps, s)
		}
	}
	slices.SortFunc(steps, func(a, b *step) int {
		return strings.Compare(slices.Min(p.rules[a].outputs), slices.Min(p.rules[b].outputs))
	})
	for _, s := range steps {
		r := p.rules[s]
		for i, program := range r.programs {
			file, target, _ := strings.Cut(program, "\x00")
			r.programs[i] = file + "\x00" + standalone(pkg, target, names)
		}
		slices.Sort(r.outputs)
		name := "generate_" + invalidInNames.ReplaceAllString(r.outputs[0], "_")
		for names[name] {
			name += "_"
		}
		names[name] = true
		pkg.Targets = append(pkg.Targets, p.targets(name, r)...)
	}
	return nil
}

// addWanted adds rules for files that no target uses, but that are wanted. It returns the
// sources that are needed instead.
func (p *processes) addWanted(used map[string]bool) []string {
	var needed []string
	for _, name := range slices.Concat(p.tree.environment.Wanted, p.tree.usedByTests(p.sources)) {
		if !p.tainted[name] || used[name] {
			continue
		}
		if _, err := p.rule(name); err != nil {
			fmt.Fprintf(os.Stderr, "convert-element-trace: no rule for %s: %v\n", name, err)
			// This isn't worth it to get all sources.
			if missing := p.missing(name); !slices.Contains(missing, "*") {
				needed = append(needed, missing...)
			}
		}
	}
	return needed
}

// addOutputs adds the labels of files that rules create.
func (p *processes) addOutputs(labels map[string]string) {
	for _, r := range p.rules {
		if r.err != nil {
			continue
		}
		for _, name := range r.outputs {
			labels[name] = "//:" + name
		}
	}
}

// standalone returns the name of a target for a program that rules can copy. One that uses
// shared libraries wouldn't find these, so it adds another that has them linked statically.
func standalone(pkg *ir.Package, name string, names map[string]bool) string {
	i := slices.IndexFunc(pkg.Targets, func(t ir.Target) bool { return t.Name == name })
	if i < 0 || len(pkg.Targets[i].DynamicDeps) == 0 {
		return name
	}
	other := name + "_standalone"
	if names[other] {
		return other
	}
	names[other] = true
	program := &pkg.Targets[i]
	if len(program.Srcs) > 0 {
		// Both consist of the same code.
		objects := *program
		objects.Name, objects.Kind = name+"_objects_0", ir.KindCCLibrary
		objects.LinkOpts, objects.DynamicDeps, objects.Tags = nil, nil, nil
		objects.ImplementationDeps, objects.Deps = objects.Deps, nil
		objects.Linkstatic, objects.Alwayslink = true, true
		objects.Visibility = []string{"//visibility:private"}
		program.Srcs, program.Copts, program.LocalDefines, program.Features = nil, nil, nil, nil
		program.Deps = append([]string{":" + objects.Name}, program.Deps...)
		copied := *program
		pkg.Targets = append(pkg.Targets, objects, copied)
	} else {
		pkg.Targets = append(pkg.Targets, *program)
	}
	added := &pkg.Targets[len(pkg.Targets)-1]
	added.Name, added.DynamicDeps, added.Visibility = other, nil, []string{"//visibility:private"}
	return other
}

// dropTemporary removes headers from targets that are gone by the end of the build,
// unless a compiler used them. Scripts like ylwrap create these in directories that
// have a different name each time.
func (p *processes) dropTemporary(pkg *ir.Package) {
	compiled := map[string]bool{}
	for _, a := range p.accesses {
		if a.Kind == "read" && a.process.compiles {
			compiled[a.Path] = true
		}
	}
	isTemporary := func(name string) bool {
		versions := p.versions[name]
		return len(versions) > 0 && versions[len(versions)-1].removed && !compiled[name]
	}
	for i := range pkg.Targets {
		target := &pkg.Targets[i]
		target.Hdrs = slices.DeleteFunc(target.Hdrs, isTemporary)
		target.TextualHdrs = slices.DeleteFunc(target.TextualHdrs, isTemporary)
	}
}

// targets returns a rule in the form of a genrule. The command first creates a tree
// that has the same layout as the one of the build, as paths tend to end up in what
// tools write.
func (p *processes) targets(name string, r *generatingRule) []ir.Target {
	inputs := ir.Target{Name: name + "_inputs", Kind: ir.KindFilegroup, Srcs: r.inputs, Visibility: []string{"//visibility:private"}}
	rule := ir.Target{Name: name, Kind: ir.KindGenrule, GenruleOuts: r.outputs, Visibility: []string{"//visibility:private"}}
	if slices.ContainsFunc(r.outputs, func(name string) bool { return slices.Contains(p.tree.environment.Wanted, name) }) {
		// Elements that consist of files of others refer to it.
		rule.Visibility = []string{"//visibility:public"}
	}
	tree := p.tree.environment.RulesRoot
	script := []string{"set -e"}
	if tree == "" {
		script = append(script, "tree=$$(mktemp -d)")
	} else {
		script = append(script, "tree="+shellQuote(tree), "mkdir -p $$tree")
	}
	copyFile := func(from, to string) string {
		return fmt.Sprintf("mkdir -p \"$$(dirname %s)\" && cp -pL %s %s", to, from, to)
	}
	if len(r.inputs) > 0 {
		rule.Srcs = append(rule.Srcs, ":"+inputs.Name)
		script = append(script, fmt.Sprintf("for f in $(execpaths :%s); do %s; done", inputs.Name,
			copyFile("$$f", "$$tree/$${f#*"+p.tree.packagePath+"/}")))
	}
	for _, program := range r.programs {
		file, target, _ := strings.Cut(program, "\x00")
		// Not a tool: this is for the same platform as everything else, so
		// there is no need to compile it twice.
		rule.Srcs = append(rule.Srcs, ":"+target)
		script = append(script, copyFile("$(execpath :"+target+")", "$$tree/"+p.quote(file)))
	}
	var directories []string
	for _, output := range r.outputs {
		directories = append(directories, "$$tree/"+p.quote(path.Dir(output)))
	}
	for _, s := range r.steps {
		directories = append(directories, "$$tree/"+p.quote(p.relative(s.process.Directory)))
	}
	script = append(script, "mkdir -p "+strings.Join(sliceutil.SortedUnique(directories), " "))
	for _, s := range r.steps {
		command := []string{"cd $$tree/" + p.quote(p.relative(s.process.Directory)) + " &&"}
		variables := slices.DeleteFunc(sortedNames(s.process.Environment), forCompilers.MatchString)
		if len(variables) > 0 {
			command = append(command, "env")
			for _, variable := range variables {
				command = append(command, p.quote(variable+"="+s.process.Environment[variable]))
			}
		}
		for _, a := range s.process.Arguments {
			command = append(command, p.quote(a))
		}
		script = append(script, "("+strings.Join(command, " ")+")")
	}
	for _, output := range r.outputs {
		script = append(script, fmt.Sprintf("cp $$tree/%s $(execpath %s)", p.quote(output), output))
	}
	rule.GenruleCmd = strings.Join(script, "; ")
	if len(r.inputs) == 0 {
		return []ir.Target{rule}
	}
	return []ir.Target{inputs, rule}
}

// forCompilers matches variables that make has for commands that compile, or for
// itself. Steps that do either don't end up in rules.
var forCompilers = regexp.MustCompile(`^(CC|CXX|CPP|CXXCPP|LD|AR|AS|NM|RANLIB|STRIP|\w*FLAGS|\w*LIBS|MAKE\w*|MFLAGS|DESTDIR)$`)

var safeInShell = regexp.MustCompile(`^[\w@%+=:,./-]+$`)

func shellQuote(s string) string {
	if safeInShell.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// quote returns an argument for the shell in the command of a genrule. Paths of
// the tree refer to the one that the command creates.
func (p *processes) quote(s string) string {
	quoted := strings.ReplaceAll(shellQuote(s), "$", "$$")
	root := p.tree.environment.SourceRoot
	if root == "" {
		root = p.tree.root
	}
	if p.tree.environment.RulesRoot == "" && strings.Contains(s, root) {
		if quoted[0] == '\'' {
			return strings.ReplaceAll(quoted, root, `'"$$tree"'`)
		}
		return strings.ReplaceAll(quoted, root, "$$tree")
	}
	return quoted
}

const generatedDirectory = "$(BINDIR)/"

// expose lets targets find headers that rules create, which aren't in the same
// directory as sources. It returns the name of a file for which that isn't
// possible, if any.
func (t *builtTree) expose(pkg *ir.Package, generated map[string]bool) string {
	if len(generated) == 0 {
		return ""
	}
	quoted, conflict := t.quoteDirectories(pkg, generated)
	if conflict != "" {
		return conflict
	}
	has := func(directory string) bool {
		rel, ok := strings.CutPrefix(directory+"/", t.packagePath+"/")
		if !ok {
			return false
		}
		for name := range generated {
			if strings.HasPrefix(name, rel) {
				return true
			}
		}
		return false
	}
	for i := range pkg.Targets {
		target := &pkg.Targets[i]
		if target.Kind != ir.KindCCLibrary && target.Kind != ir.KindCCBinary || len(target.Srcs) == 0 || strings.HasPrefix(target.Srcs[0], ":") {
			continue
		}
		var copts []string
		for j := 0; j < len(target.Copts); j++ {
			flag := target.Copts[j]
			copts = append(copts, flag)
			if directory, ok := strings.CutPrefix(flag, "-I"); ok && has(directory) {
				copts = append(copts, "-I"+generatedDirectory+directory)
			}
			if (flag == "-iquote" || flag == "-isystem" || flag == "-idirafter") && j+1 < len(target.Copts) {
				j++
				copts = append(copts, target.Copts[j])
				if has(target.Copts[j]) {
					copts = append(copts, flag, generatedDirectory+target.Copts[j])
				}
			}
		}
		for _, directory := range quoted {
			copts = append(copts, "-iquote", directory)
		}
		target.Copts = copts
	}
	return ""
}

var quotedInclude = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*include(?:_next)?[ \t]*"([^"\n]+)"`)

// quoteDirectories returns the directories to search in addition, because code
// includes a file next to it, of which only one of both is generated. Compilers
// search these before others. If that would have code find another file than it
// should, this returns the name of the one that causes it.
func (t *builtTree) quoteDirectories(pkg *ir.Package, generated map[string]bool) (directories []string, conflict string) {
	files, searched := t.filesAndDirectories(pkg)
	added, elsewhere := t.crossingIncludes(files, generated)
	for _, a := range added {
		for _, included := range elsewhere {
			found := path.Join(a.directory, included)
			if !files[found] || generated[found] != a.generated {
				continue
			}
			for _, other := range searched {
				if candidate := path.Join(other, included); candidate != found && files[candidate] {
					return nil, a.cause
				}
			}
		}
		prefix := ""
		if a.generated {
			prefix = generatedDirectory
		}
		directories = append(directories, prefix+path.Join(t.packagePath, a.directory))
	}
	return directories, ""
}

// filesAndDirectories returns the files that targets which compile code have, and the
// directories in which these look for headers.
func (t *builtTree) filesAndDirectories(pkg *ir.Package) (files map[string]bool, searched []string) {
	files = map[string]bool{}
	for _, target := range pkg.Targets {
		if target.Kind != ir.KindCCLibrary && target.Kind != ir.KindCCBinary {
			continue
		}
		for _, name := range slices.Concat(target.Srcs, target.Hdrs, target.TextualHdrs) {
			if !strings.HasPrefix(name, ":") {
				files[name] = true
			}
		}
		for _, flag := range target.Copts {
			if directory, ok := strings.CutPrefix(strings.TrimPrefix(flag, "-I")+"/", t.packagePath+"/"); ok {
				searched = append(searched, path.Clean(directory))
			}
		}
	}
	return files, sliceutil.SortedUnique(searched)
}

// quoteDirectory is one to search for files that are included in quotes.
type quoteDirectory struct {
	directory string
	// generated is whether this is about the files that rules generate.
	generated bool
	// cause is the generated file because of which that's necessary.
	cause string
}

// crossingIncludes returns the directories in which generated files and sources include
// each other, and the names in other quoted includes, which aren't of a file that is
// next to the one that includes it.
func (t *builtTree) crossingIncludes(files, generated map[string]bool) (added []quoteDirectory, elsewhere []string) {
	seen := map[string]bool{}
	for _, name := range sortedNames(files) {
		body, err := os.ReadFile(filepath.Join(t.root, name))
		if err != nil {
			continue
		}
		directory := path.Dir(name)
		for _, match := range quotedInclude.FindAllSubmatch(body, -1) {
			included := string(match[1])
			target := path.Join(directory, included)
			if !files[target] {
				elsewhere = append(elsewhere, included)
				continue
			}
			a := quoteDirectory{directory, generated[target], name}
			if a.generated {
				a.cause = target
			}
			if key := fmt.Sprint(directory, a.generated); generated[target] != generated[name] && !seen[key] {
				seen[key] = true
				added = append(added, a)
			}
		}
	}
	slices.SortFunc(added, func(a, b quoteDirectory) int {
		if order := strings.Compare(a.directory, b.directory); order != 0 || a.generated == b.generated {
			return order
		} else if a.generated {
			return 1
		}
		return -1
	})
	return added, elsewhere
}
