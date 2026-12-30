package recognize

import (
	"bufio"
	"io"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var executed = regexp.MustCompile(`execve\("([^"]+)", \[(.*)\], `)

var argument = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

// Compiler is a driver, with the options that select what it compiles for.
type Compiler struct {
	Path    string
	Options []string
}

// NewCompiler takes the arguments of a command, and leaves out other options.
func NewCompiler(path string, args []string) Compiler {
	c := Compiler{Path: path}
	for i, option := range args {
		switch option {
		case "-target", "--target", "--sysroot":
			// These have the value as the next argument.
			if i+1 < len(args) {
				option = "--" + strings.TrimLeft(option, "-") + "=" + args[i+1]
			}
		case "-m32", "-m64", "-mx32":
		default:
			if !selects.MatchString(option) {
				continue
			}
		}
		if !slices.Contains(c.Options, option) {
			c.Options = append(c.Options, option)
		}
	}
	slices.Sort(c.Options)
	return c
}

var selects = regexp.MustCompile(`^--(target|sysroot|gcc-toolchain|gcc-install-dir)=`)

// Drivers returns the compilers that a trace of build-tracer has, leaving out those
// that commands only asked for their version, or that a check of configure used.
func Drivers(trace io.Reader) ([]Compiler, error) {
	found := map[string]Compiler{}
	reader := bufio.NewReader(trace)
	for {
		line, err := reader.ReadString('\n')
		match := executed.FindStringSubmatch(line)
		if match != nil && filepath.IsAbs(match[1]) && language(filepath.Base(match[1])) != "" && compiles(match[2]) {
			c := NewCompiler(match[1], arguments(match[2]))
			found[c.String()] = c
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	var result []Compiler
	for _, key := range slices.Sorted(maps.Keys(found)) {
		result = append(result, found[key])
	}
	return result, nil
}

// String returns the same as a variable like CC has.
func (c Compiler) String() string {
	return strings.Join(append([]string{c.Path}, c.Options...), " ")
}

// arguments parses those that a trace has, without the name of the program.
func arguments(list string) []string {
	var result []string
	for _, quoted := range argument.FindAllString(list, -1) {
		value, err := strconv.Unquote(quoted)
		if err != nil {
			value = quoted[1 : len(quoted)-1]
		}
		result = append(result, value)
	}
	return result[min(1, len(result)):]
}

func compiles(arguments string) bool {
	return !strings.Contains(arguments, "conftest") &&
		(strings.Contains(arguments, `"-c"`) || strings.Contains(arguments, `"-o"`) || strings.Contains(arguments, `"-S"`))
}
