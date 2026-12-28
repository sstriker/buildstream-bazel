package plan

import (
	"fmt"
	"path"
	"strings"
)

// Ignored returns patterns for glob() that match what a .dockerignore file does.
func Ignored(content string) ([]string, error) {
	var result []string
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "!") {
			return nil, fmt.Errorf(".dockerignore: exceptions such as %s are not supported yet", line)
		}
		if strings.ContainsAny(line, `[\`) {
			return nil, fmt.Errorf(".dockerignore: the pattern %s is not supported yet", line)
		}
		pattern := strings.TrimPrefix(path.Clean("/"+line), "/")
		if pattern == "" {
			continue
		}
		result = append(result, pattern)
		if path.Base(pattern) != "**" {
			result = append(result, pattern+"/**")
		}
	}
	return result, nil
}
