package recognize

import (
	"bufio"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var executed = regexp.MustCompile(`execve\("([^"]+)", \[(.*)\], `)

// Drivers returns the paths of compilers that a trace of build-tracer has, leaving
// out those that commands only asked for their version, or that a check of
// configure used.
func Drivers(trace io.Reader) ([]string, error) {
	found := map[string]bool{}
	reader := bufio.NewReader(trace)
	for {
		line, err := reader.ReadString('\n')
		match := executed.FindStringSubmatch(line)
		if match != nil && filepath.IsAbs(match[1]) && language(filepath.Base(match[1])) != "" && compiles(match[2]) {
			found[match[1]] = true
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	var result []string
	for path := range found {
		result = append(result, path)
	}
	slices.Sort(result)
	return result, nil
}

func compiles(arguments string) bool {
	return !strings.Contains(arguments, "conftest") &&
		(strings.Contains(arguments, `"-c"`) || strings.Contains(arguments, `"-o"`) || strings.Contains(arguments, `"-S"`))
}
