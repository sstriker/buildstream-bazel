package buildfile

import (
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"

	"github.com/bazelbuild/buildtools/build"
)

var (
	command       = regexp.MustCompile(`\A    cmd = "((?:[^"\\]|\\.)*)",\n\z`)
	firstWord     = regexp.MustCompile(`\A([\w.+-]+) `)
	shellSyntax   = regexp.MustCompile("[;&|`]|\\$\\$\\(")
	allSources    = regexp.MustCompile(`\$(?:<|\(SRCS\)|\(<\))`)
	sources       = regexp.MustCompile(`(?ms)^    srcs = \[(.*?)\]`)
	dependencies  = regexp.MustCompile(`(?ms)^    deps = \[(.*?)\]`)
	quoted        = regexp.MustCompile(`"([^"]+)"`)
	targetName    = regexp.MustCompile(`[/:]([^/:"]+)"`)
	genruleTool   = regexp.MustCompile(`\A    cmd = "([a-z][\w.+-]*) `)
	usesSources   = regexp.MustCompile(`\$(?:<|\(SRCS\))`)
	compilerCrate = regexp.MustCompile(`\A(?:(?:autocfg|cc|cfg_aliases|find_msvc_tools|rustc_version|rustversion|semver|shlex|version_check|vcpkg)(?:[-_.].*)?)\z`)
)

// UseSandbox runs programs that generate code in the sandbox of the element, of which this
// is the repository.
func (l Lines) UseSandbox(repository string) error {
	enter, files := "@"+repository+"//:enter.sh", "@"+repository+"//:files"
	return l.Rules(func(begin, end int) error {
		switch l[begin] {
		case "genrule(\n":
			return l.useSandboxForGenrule(begin, end, enter, files)
		case "cargo_build_script(\n":
			rule := strings.Join(l[begin:end], "")
			if usesOnlyCompiler(rule) {
				return nil
			}
			l.SetVariable(begin, end, "build_script_env", "CARGO_BUILD_SCRIPT_WRAPPER", "$(execpath "+enter+")")
			l.AddTo(begin, end, "tools", enter, files)
		}
		return nil
	})
}

// usesOnlyCompiler returns whether a build script has no dependencies other than crates
// that help it to ask or run the compiler.
func usesOnlyCompiler(rule string) bool {
	deps := dependencies.FindStringSubmatch(rule)
	if deps == nil {
		return true
	}
	for _, match := range targetName.FindAllStringSubmatch(deps[1], -1) {
		if !compilerCrate.MatchString(match[1]) {
			return false
		}
	}
	return true
}

func (l Lines) useSandboxForGenrule(begin, end int, enter, files string) error {
	line := begin
	for ; line < end && !strings.HasPrefix(l[line], "    cmd = "); line++ {
	}
	if line == end {
		return fmt.Errorf("a genrule has no command: %s", strings.Join(l[begin:end], ""))
	}
	text := command.FindStringSubmatch(l[line])
	if text == nil {
		return fmt.Errorf("unexpected format of a command: %s", l[line])
	}
	cmd := text[1]
	if program := firstWord.FindStringSubmatch(cmd); program != nil && BasicCommands[program[1]] &&
		program[1] != "env" && program[1] != "sh" && program[1] != "bash" && !shellSyntax.MatchString(cmd) {
		return nil
	}
	// What gets added to srcs isn't for the command.
	if allSources.MatchString(cmd) {
		var paths []string
		if srcs := sources.FindStringSubmatch(strings.Join(l[begin:end], "")); srcs != nil {
			for _, name := range quoted.FindAllStringSubmatch(srcs[1], -1) {
				paths = append(paths, "$(execpaths "+name[1]+")")
			}
		}
		cmd = allSources.ReplaceAllLiteralString(cmd, strings.Join(paths, " "))
	}
	l[line] = fmt.Sprintf("    cmd = \"$(execpath %s) /bin/sh -e -c '%s'\",\n", enter, strings.ReplaceAll(cmd, "'", `'\\''`))
	l.AddTo(begin, end, "tools", enter)
	// Not in tools, as Bonanza wants these to be executable.
	l.AddTo(begin, end, "srcs", files)
	return nil
}

// UseRootfs runs the programs of genrules inside of the rootfs, instead of those of the
// worker. This has to run in there as well.
func (l Lines) UseRootfs() error {
	const enter, files = "@ubuntu_rootfs//:enter.sh", "@ubuntu_rootfs//:rootfs"
	begin := 0
	for i, line := range l {
		if line == "genrule(\n" {
			begin = i
		}
		program := genruleTool.FindStringSubmatch(line)
		if program == nil || BasicCommands[program[1]] || usesSources.MatchString(line) {
			continue
		}
		if _, err := os.Stat("/usr/bin/" + program[1]); err != nil {
			continue
		}
		l[i] = strings.Replace(line, program[1], "$(execpath "+enter+") "+program[1], 1)
		end, err := l.End(i)
		if err != nil {
			return err
		}
		l.AddTo(begin, end, "tools", enter)
		// Not in tools, as Bonanza wants these to be executable.
		l.AddTo(begin, end, "srcs", files)
	}
	return nil
}

// WriteHeaders creates headers that rules only write the content of.
//
// Code can include these relative to its own directory, which doesn't exist among the
// outputs of actions.
func (l Lines) WriteHeaders(directory string) error {
	return l.Rules(func(begin, end int) error {
		if l[begin] != "write_file(\n" {
			return nil
		}
		h, err := parseWriteFile(strings.Join(l[begin:end+1], ""))
		if err != nil || h == nil {
			return err
		}
		full := path.Join(directory, h.out)
		if !isHeader(h.out) || h.isExecutable {
			return nil
		}
		if _, err := os.Stat(full); err == nil {
			return nil
		}
		if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(full, []byte(strings.Join(h.content, "\n")), 0o644); err != nil {
			return err
		}
		text := fmt.Sprintf("exports_files([\"%s\"])\n", h.out)
		if h.name != h.out {
			text += fmt.Sprintf("\nfilegroup(\n    name = \"%s\",\n    srcs = [\"%s\"],\n    visibility = [\"//visibility:public\"],\n)\n", h.name, h.out)
		}
		l[begin] = text
		for i := begin + 1; i <= end; i++ {
			l[i] = ""
		}
		return nil
	})
}

func isHeader(name string) bool {
	return strings.HasSuffix(name, ".h") || strings.HasSuffix(name, ".hh") || strings.HasSuffix(name, ".hpp")
}

type writeFile struct {
	name, out    string
	content      []string
	isExecutable bool
}

// parseWriteFile returns nil if an attribute depends on the configuration.
func parseWriteFile(text string) (*writeFile, error) {
	file, err := build.ParseBuild(Name, []byte(text))
	if err != nil {
		return nil, err
	}
	call, ok := file.Stmt[0].(*build.CallExpr)
	if !ok {
		return nil, fmt.Errorf("this is not a rule: %s", text)
	}
	result := &writeFile{}
	for _, argument := range call.List {
		assignment, ok := argument.(*build.AssignExpr)
		if !ok || !isLiteral(assignment.RHS) {
			return nil, nil
		}
		switch assignment.LHS.(*build.Ident).Name {
		case "name":
			result.name = stringValue(assignment.RHS)
		case "out":
			result.out = stringValue(assignment.RHS)
		case "content":
			result.content, _ = stringList(assignment.RHS)
		case "is_executable":
			value, ok := assignment.RHS.(*build.Ident)
			result.isExecutable = ok && value.Name == "True"
		}
	}
	return result, nil
}

func isLiteral(e build.Expr) bool {
	switch e := e.(type) {
	case *build.StringExpr, *build.LiteralExpr:
		return true
	case *build.Ident:
		return isConstant(e)
	case *build.ListExpr:
		for _, element := range e.List {
			if !isLiteral(element) {
				return false
			}
		}
		return true
	}
	return false
}

func isConstant(e *build.Ident) bool {
	return e.Name == "True" || e.Name == "False" || e.Name == "None"
}

func stringValue(e build.Expr) string {
	if s, ok := e.(*build.StringExpr); ok {
		return s.Value
	}
	return ""
}

// stringList returns the value of a list of strings. The other result is false for anything else.
func stringList(e build.Expr) ([]string, bool) {
	list, ok := e.(*build.ListExpr)
	if !ok {
		return nil, false
	}
	result := make([]string, 0, len(list.List))
	for _, element := range list.List {
		s, ok := element.(*build.StringExpr)
		if !ok {
			return nil, false
		}
		result = append(result, s.Value)
	}
	return result, true
}
