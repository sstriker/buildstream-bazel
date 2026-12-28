package plan

import (
	"fmt"
	"path"
	"strings"
)

// Ignored returns the patterns of a .dockerignore file in the syntax of glob().
// The ones that start with ! include what earlier ones exclude.
func Ignored(content string) ([]string, error) {
	var result []string
	for _, line := range strings.Split(strings.TrimPrefix(content, "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line, include := strings.CutPrefix(line, "!")
		if strings.ContainsAny(line, `[\`) {
			return nil, fmt.Errorf(".dockerignore: the pattern %s is not supported yet", line)
		}
		pattern := strings.TrimPrefix(path.Clean("/"+strings.TrimSpace(line)), "/")
		if pattern == "" {
			continue
		}
		patterns := []string{pattern}
		if path.Base(pattern) != "**" {
			patterns = append(patterns, pattern+"/**")
		}
		for _, p := range patterns {
			if include {
				p = "!" + p
			}
			result = append(result, p)
		}
	}
	return result, nil
}

// globs returns an expression for the files that aren't excluded.
func globs(patterns []string) string {
	after := func(patterns []string) []string {
		exclude := []string{}
		for _, p := range patterns {
			if !strings.HasPrefix(p, "!") {
				exclude = append(exclude, p)
			}
		}
		return exclude
	}
	glob := func(include, exclude []string, empty string) string {
		result := "glob(" + literal(include)
		if len(exclude) > 0 {
			result += ", exclude = " + literal(exclude)
		}
		return result + empty + ")"
	}
	result := []string{glob([]string{"**"}, after(patterns), "")}
	for i := 0; i < len(patterns); i++ {
		include := []string{}
		for ; i < len(patterns) && strings.HasPrefix(patterns[i], "!"); i++ {
			include = append(include, patterns[i][1:])
		}
		if len(include) > 0 {
			result = append(result, glob(include, after(patterns[i:]), ", allow_empty = True"))
		}
	}
	if len(result) == 1 {
		return result[0]
	}
	// These can have files in common, which lists of labels can't.
	return "{f: None for f in " + strings.Join(result, " + ") + "}.keys()"
}
