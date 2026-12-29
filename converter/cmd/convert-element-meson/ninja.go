package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/converter/ir"
	"github.com/sstriker/buildstream-bazel/internal/sliceutil"
)

// buildFile has the commands that Meson wrote for ninja. Introspection data
// has those of custom targets without most substitutions, and lacks the ones of
// generators.
type buildFile struct {
	graph     *ninja.Graph
	byOutput  map[string]*ninja.Build
	opts      LowerOptions
	finder    *headerFinder
	decode    func(path string) (*wrappedCommand, error)
	libraries map[string]string
	programs  map[string]string
	groups    map[string][]string
}

// wrappedCommand is one that Meson runs itself, as it needs more than ninja can
// express.
type wrappedCommand struct {
	Command []string          `json:"command"`
	Env     map[string]string `json:"env"`
	Capture string            `json:"capture"`
	Feed    string            `json:"feed"`
	Workdir string            `json:"workdir"`
}

// loadBuildFile returns nil if there is none, as is the case for recorded
// introspection data.
func loadBuildFile(opts LowerOptions) (*buildFile, error) {
	path := filepath.Join(opts.BuildDir, "build.ninja")
	if _, err := os.Stat(path); opts.BuildDir == "" || err != nil {
		return nil, nil
	}
	graph, err := ninja.ParseFile(path)
	if err != nil {
		return nil, err
	}
	b := &buildFile{
		graph:     graph,
		byOutput:  map[string]*ninja.Build{},
		opts:      opts,
		decode:    decodeCommand,
		libraries: map[string]string{},
		programs:  map[string]string{},
		groups:    map[string][]string{},
	}
	for _, build := range graph.Builds {
		for _, out := range slices.Concat(build.Outputs, build.ImplicitOuts) {
			b.byOutput[filepath.Clean(out)] = build
		}
	}
	return b, nil
}

// decodeCommand reads what Meson passes to itself, in a format of its own.
func decodeCommand(path string) (*wrappedCommand, error) {
	script, err := os.CreateTemp("", "decode-*.py")
	if err != nil {
		return nil, err
	}
	defer os.Remove(script.Name())
	if _, err := script.WriteString(`import json, pickle, sys
with open(sys.argv[1], "rb") as f:
    exe = pickle.load(f)
json.dump({
    "command": (exe.exe_wrapper.get_command() if exe.exe_wrapper else []) + exe.cmd_args,
    "env": exe.env.get_env({}) if exe.env else {},
    "capture": exe.capture or "",
    "feed": exe.feed or "",
    "workdir": exe.workdir or "",
}, sys.stdout)
`); err != nil {
		return nil, err
	}
	if err := script.Close(); err != nil {
		return nil, err
	}
	var stderr bytes.Buffer
	cmd := exec.Command("meson", "runpython", script.Name(), path)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w: %s", path, err, stderr.String())
	}
	result := &wrappedCommand{}
	return result, json.Unmarshal(out, result)
}

// unwrap returns the command that Meson would run, if it is told to run one.
func (b *buildFile) unwrap(words []string) (*wrappedCommand, error) {
	i := slices.Index(words, "--internal")
	if i < 0 || i+1 == len(words) || words[i+1] != "exe" || !strings.HasPrefix(filepath.Base(words[max(i-1, 0)]), "meson") {
		return &wrappedCommand{Command: words}, nil
	}
	result := &wrappedCommand{}
	for words = words[i+2:]; len(words) > 1; words = words[2:] {
		switch words[0] {
		case "--capture":
			result.Capture = words[1]
		case "--feed":
			result.Feed = words[1]
		case "--unpickle":
			path := words[1]
			if !filepath.IsAbs(path) {
				path = filepath.Join(b.opts.BuildDir, path)
			}
			return b.decode(path)
		case "--":
			result.Command = words[1:]
			return result, nil
		default:
			return nil, fmt.Errorf("unknown option %s of meson --internal exe", words[0])
		}
	}
	return nil, fmt.Errorf("meson --internal exe without a command")
}

// inputs are what a command reads, by how Bazel refers to them.
type inputs struct {
	srcs  map[string]bool // paths relative to the package
	tools map[string]string
	// libraries are of the project itself, which the command loads or reads.
	libraries map[string]string
	// copies are the sources that Meson also has in the build directory.
	copies map[string]bool
}

func newInputs() inputs {
	return inputs{srcs: map[string]bool{}, tools: map[string]string{}, libraries: map[string]string{}, copies: map[string]bool{}}
}

// place adds a file that a command refers to, unless it isn't of the project.
func (b *buildFile) place(in *inputs, path string) error {
	if !filepath.IsAbs(path) {
		path = filepath.Join(b.opts.BuildDir, path)
	}
	path = filepath.Clean(path)
	if isUnderDir(path, b.opts.BuildDir) {
		rel, err := filepath.Rel(b.opts.BuildDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if label, ok := b.programs[rel]; ok {
			in.tools[rel] = label
			return nil
		}
		if label, ok := b.libraries[rel]; ok {
			in.libraries[rel] = label
			return nil
		}
		if b.byOutput[rel] != nil && b.copyOf([]string{rel}) != "" {
			in.srcs[rel], in.copies[rel] = true, true
			return nil
		}
		if b.finder.generated[rel] || b.finder.configure(path, rel) {
			in.srcs[rel] = true
		}
		return nil
	}
	if rel := projectInclude(path, b.opts.SourceRoot); rel != "" && rel != "." {
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			if modules := modulesNextTo(path); len(modules) > 0 {
				in.srcs[b.group("scripts_"+filepath.Dir(rel), append(modules, path))] = true
			} else {
				in.srcs[rel] = true
			}
		} else if err == nil && info.IsDir() {
			if files := filesIn(path); len(files) > 0 {
				in.srcs[b.group("files_"+rel, files)] = true
			}
		}
	}
	return nil
}

// group returns the label of a target for files that commands may read. Many
// commands of a project tend to use the same script.
func (b *buildFile) group(name string, paths []string) string {
	name = ruleName(name)
	if _, ok := b.groups[name]; !ok {
		var files []string
		for _, path := range paths {
			files = append(files, projectInclude(path, b.opts.SourceRoot))
		}
		b.groups[name] = sliceutil.SortedUnique(files)
	}
	return ":" + name
}

// maxFiles limits how many files get declared for a directory that a command
// refers to.
const maxFiles = 1000

func filesIn(dir string) []string {
	var files []string
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		switch {
		case err != nil:
			return nil
		case entry.IsDir() && entry.Name() == ".git" || len(files) > maxFiles:
			return filepath.SkipDir
		case entry.Type().IsRegular() && !strings.ContainsAny(entry.Name(), " :$\"\\"):
			files = append(files, path)
		}
		return nil
	})
	if len(files) > maxFiles {
		return nil
	}
	return files
}

// modulesNextTo returns the files that a Python script may import.
func modulesNextTo(script string) []string {
	if filepath.Ext(script) != ".py" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Dir(script))
	if err != nil {
		return nil
	}
	var modules []string
	for _, entry := range entries {
		path := filepath.Join(filepath.Dir(script), entry.Name())
		if entry.IsDir() {
			if _, err := os.Stat(filepath.Join(path, "__init__.py")); err == nil {
				modules = append(modules, filesIn(path)...)
			}
		} else if filepath.Ext(path) == ".py" && path != script && entry.Type().IsRegular() {
			modules = append(modules, path)
		}
	}
	return modules
}

// pathsIn returns what may be paths in an argument, such as of -Idir and
// --option=file.
func pathsIn(word string) []string {
	paths := []string{word}
	if _, value, ok := strings.Cut(word, "="); ok {
		paths = append(paths, value)
	}
	if strings.HasPrefix(word, "-") && len(word) > 2 {
		paths = append(paths, word[2:])
	}
	return paths
}

// lowerCommand converts what ninja runs to write the given files, which are
// relative to the build directory. The command runs in a copy of the directories
// that Meson configured, as it can refer to these in any way.
func (b *buildFile) lowerCommand(name string, outs []string) (ir.Target, error) {
	build := b.byOutput[outs[0]]
	if build == nil {
		return ir.Target{}, fmt.Errorf("nothing writes %s", outs[0])
	}
	command, ok := ninja.CommandFor(b.graph, build)
	if !ok {
		return ir.Target{}, fmt.Errorf("%s has no command", outs[0])
	}
	words, err := splitWords(command)
	if err != nil {
		return ir.Target{}, err
	}
	wrapped, err := b.unwrap(words)
	if err != nil {
		return ir.Target{}, err
	}
	in := newInputs()
	for _, path := range slices.Concat(build.Inputs, build.ImplicitInputs, build.OrderOnly) {
		if err := b.place(&in, path); err != nil {
			return ir.Target{}, err
		}
	}
	for _, word := range append(slices.Clone(wrapped.Command), wrapped.Feed) {
		for _, path := range pathsIn(word) {
			// Not everything is a path, so skip what is only a word.
			if strings.Contains(path, "/") {
				if err := b.place(&in, path); err != nil {
					return ir.Target{}, err
				}
			}
		}
	}
	for _, out := range outs {
		delete(in.srcs, out)
		delete(in.copies, out)
	}
	return ir.Target{
		Name:         name,
		Kind:         ir.KindGenrule,
		Srcs:         slices.Sorted(maps.Keys(in.srcs)),
		GenruleOuts:  outs,
		GenruleTools: sliceutil.SortedUnique(slices.Concat(slices.Collect(maps.Values(in.tools)), slices.Collect(maps.Values(in.libraries)))),
		GenruleCmd:   b.render(wrapped, in, outs),
		Visibility:   []string{"//visibility:public"},
		Tags:         []string{"meson-codegen-custom-target"},
	}, nil
}

// suffices returns whether a rule for a custom target has everything that ninja
// knows about it.
func (b *buildFile) suffices(t Target, rule ir.Target) bool {
	if len(rule.GenruleOuts) == 0 {
		return false
	}
	build := b.byOutput[rule.GenruleOuts[0]]
	if build == nil || len(t.TargetSources) == 0 {
		return true
	}
	command, _ := ninja.CommandFor(b.graph, build)
	words, err := splitWords(command)
	if err != nil || slices.Contains(words, "--internal") {
		return false
	}
	for _, word := range t.TargetSources[0].Compiler {
		if strings.HasPrefix(word, "-") || strings.HasPrefix(word, "@") || word == "" {
			if strings.Contains(word, b.opts.SourceRoot) || strings.Contains(word, b.opts.BuildDir) {
				return false
			}
			continue
		}
		if filepath.IsAbs(word) && (isUnderDir(word, b.opts.SourceRoot) || isUnderDir(word, b.opts.BuildDir)) {
			if !slices.Contains(rule.Srcs, projectInclude(word, b.opts.SourceRoot)) || len(modulesNextTo(word)) > 0 {
				return false
			}
		}
	}
	declared := newInputs()
	for _, path := range slices.Concat(build.Inputs, build.ImplicitInputs) {
		if b.place(&declared, path) != nil {
			return false
		}
	}
	if len(declared.tools)+len(declared.libraries) > 0 {
		return false
	}
	for src := range declared.srcs {
		if !slices.Contains(rule.Srcs, src) {
			return false
		}
	}
	return true
}

// parameters returns the arguments of the command that writes a file.
func (b *buildFile) parameters(out string) []string {
	command, _ := ninja.CommandFor(b.graph, b.byOutput[out])
	words, _ := splitWords(command)
	return words
}

// copyOf returns the path of a file if a command only copies it from the source
// to the build directory, at the same place. Projects do that for scripts.
func (b *buildFile) copyOf(outs []string) string {
	if b == nil || len(outs) != 1 {
		return ""
	}
	words := b.parameters(outs[0])
	i := slices.IndexFunc(words, func(word string) bool {
		return filepath.Base(word) == "cp" || word == "copy" || word == "copyfile"
	})
	if i < 0 || len(words) != i+3 {
		return ""
	}
	source, out := words[i+1], words[i+2]
	if !filepath.IsAbs(source) {
		source = filepath.Join(b.opts.BuildDir, source)
	}
	if projectInclude(filepath.Clean(source), b.opts.SourceRoot) != outs[0] || filepath.Clean(out) != outs[0] {
		return ""
	}
	return outs[0]
}

// buildDirectory is where commands run, relative to the source tree.
const buildDirectory = "_build"

func (b *buildFile) render(command *wrappedCommand, in inputs, outs []string) string {
	directories := map[string]bool{}
	for _, out := range outs {
		directories[filepath.Dir(out)] = true
	}
	lines := []string{
		`root="$$PWD"`,
		`src="$$(mktemp -d)"`,
		`mkdir -p` + joinPrefixed(` "$$src/`+buildDirectory+`/`, slices.Sorted(maps.Keys(directories)), `"`),
	}
	if len(in.srcs) > 0 {
		// Generated files are below $(RULEDIR), which ends in the path of the
		// package. That is where those of the source tree are.
		lines = append(lines, `gen="$(RULEDIR)/"`, `pkg="$${gen#*/bin/}"`,
			`for f in $(SRCS); do case "$$f" in "$$gen"*) to="`+buildDirectory+`/$${f#"$$gen"}" ;; `+
				`*) to="$${f#"$$pkg"}" ;; esac; `+
				`mkdir -p "$$src/$$(dirname "$$to")"; cp -L "$$f" "$$src/$$to"; done`)
	}
	// Scripts may look for others next to them, so in the build directory.
	for _, rel := range slices.Sorted(maps.Keys(in.copies)) {
		lines = append(lines, fmt.Sprintf(`mkdir -p "$$src/%[1]s/%[2]s" && cp "$$src/%[3]s" "$$src/%[1]s/%[3]s"`,
			buildDirectory, filepath.Dir(rel), rel))
	}
	for _, rel := range slices.Sorted(maps.Keys(in.tools)) {
		lines = append(lines, fmt.Sprintf(`mkdir -p "$$src/%[1]s/%[2]s" && ln -s "$$root/$(execpath %[3]s)" "$$src/%[1]s/%[4]s"`,
			buildDirectory, filepath.Dir(rel), in.tools[rel], rel))
	}
	for _, rel := range slices.Sorted(maps.Keys(in.libraries)) {
		// A library has several files, of which one is of the right type.
		ext := filepath.Ext(rel)
		if ext != ".a" {
			ext = ".so"
		}
		lines = append(lines, fmt.Sprintf(`mkdir -p "$$src/%[1]s/%[2]s" && for f in $(execpaths %[3]s); do case "$$f" in *%[4]s) cp -L "$$f" "$$src/%[1]s/%[5]s" ;; esac; done`,
			buildDirectory, filepath.Dir(rel), in.libraries[rel], ext, rel))
	}
	directory := buildDirectory
	if command.Workdir != "" {
		directory = command.Workdir
	}
	var run strings.Builder
	if strings.HasPrefix(directory, "/") {
		run.WriteString("cd " + b.renderWord(directory) + " && ")
	} else {
		run.WriteString(`cd "$$src/` + directory + `" && `)
	}
	for _, name := range slices.Sorted(maps.Keys(command.Env)) {
		run.WriteString(name + "=" + b.renderWord(command.Env[name]) + " ")
	}
	for i, word := range command.Command {
		if i > 0 {
			run.WriteByte(' ')
		}
		run.WriteString(b.renderWord(word))
	}
	if command.Feed != "" {
		run.WriteString(" < " + b.renderWord(command.Feed))
	}
	if command.Capture != "" {
		run.WriteString(" > " + b.renderWord(command.Capture))
	}
	lines = append(lines, run.String())
	for _, out := range outs {
		lines = append(lines, fmt.Sprintf(`cp "$$src/%s/%s" "$$root/$(RULEDIR)/%s"`, buildDirectory, out, out))
	}
	return strings.Join(lines, " && ")
}

func joinPrefixed(prefix string, items []string, suffix string) string {
	var result strings.Builder
	for _, item := range items {
		result.WriteString(prefix + item + suffix)
	}
	return result.String()
}

// renderWord quotes an argument, in which paths of the directories that Meson
// used get replaced by those at the time of the build.
func (b *buildFile) renderWord(word string) string {
	const source, build = "\x01", "\x02"
	if rel, err := filepath.Rel(b.opts.BuildDir, b.opts.SourceRoot); err == nil && rel != ".." {
		word = strings.ReplaceAll(word, rel+"/", "../")
		if word == rel {
			word = ".."
		}
	}
	// Either may contain the other.
	longest, shortest := [2]string{b.opts.BuildDir, build}, [2]string{b.opts.SourceRoot, source}
	if len(longest[0]) < len(shortest[0]) {
		longest, shortest = shortest, longest
	}
	word = strings.ReplaceAll(word, longest[0], longest[1])
	word = strings.ReplaceAll(word, shortest[0], shortest[1])
	word = strings.ReplaceAll(word, build, source+"/"+buildDirectory)
	// Directories of which no files are used don't exist.
	for previous := ""; previous != word; {
		previous = word
		word = parentOfDirectory.ReplaceAllStringFunc(word, func(match string) string {
			if match == "../../" {
				return match
			}
			return ""
		})
	}
	var parts []string
	for part := range strings.SplitSeq(word, source) {
		if part != "" {
			part = strings.ReplaceAll(shellQuote(part), "$", "$$")
		}
		parts = append(parts, part)
	}
	if word == "" {
		return "''"
	}
	return strings.Join(parts, `"$$src"`)
}

var parentOfDirectory = regexp.MustCompile(`[^/=\x01\x02]+/\.\./`)

// splitWords splits a command like a shell does. Meson quotes each argument, so
// anything else that is special to shells is unexpected.
func splitWords(command string) ([]string, error) {
	var words []string
	var word strings.Builder
	quote, started := byte(0), false
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote == '\'' && c != '\'', quote == '"' && c != '"' && c != '\\':
			word.WriteByte(c)
		case quote != 0 && c == quote:
			quote = 0
		case c == '\'' || c == '"':
			quote, started = c, true
		case c == '\\' && i+1 < len(command):
			i++
			word.WriteByte(command[i])
			started = true
		case c == ' ':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		case strings.IndexByte("|&;<>()$`", c) >= 0:
			return nil, fmt.Errorf("unsupported syntax in the command %q", command)
		default:
			word.WriteByte(c)
			started = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unbalanced quotes in the command %q", command)
	}
	if started {
		words = append(words, word.String())
	}
	return words, nil
}
