// Package patterns has regular expressions that several programs use.
package patterns

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Full returns an expression that has to match all of a string.
func Full(expression string) *regexp.Regexp {
	return regexp.MustCompile(`\A(?:` + expression + `)\z`)
}

var (
	variable       = regexp.MustCompile(`(?m)^[ \t]*([\w.]+)[ \t]*=[ \t]*(.*?)[ \t]*$`)
	compilerFlags  = regexp.MustCompile(`(?mi)^[ \t]*Cflags[ \t]*:(.*)$`)
	reference      = regexp.MustCompile(`\$\{([\w.]+)\}`)
	directoryFlags = regexp.MustCompile(`(?:\A|\s)-I\s*(\S+)`)
	includeOf      = regexp.MustCompile(`(?m)^[ \t]*#[ \t]*(?:include|include_next|import)[ \t]*[<"]([^>"\n]+)[>"]`)
	separators     = regexp.MustCompile(`[-_.]+`)

	// Distribution matches files that tell which Python package is installed.
	Distribution = Full(`(usr/lib/python[^/]+/site-packages)/([^/]+)-[^-/]+\.(?:dist|egg)-info(/.*)?`)
)

// IncludeDirectories returns the directories that a file of pkg-config tells to search.
func IncludeDirectories(contents string) []string {
	variables := map[string]string{}
	for _, match := range variable.FindAllStringSubmatch(contents, -1) {
		variables[match[1]] = match[2]
	}
	var result []string
	for _, match := range compilerFlags.FindAllStringSubmatch(contents, -1) {
		flags := match[1]
		// Variables can refer to others.
		for range 10 {
			flags = reference.ReplaceAllStringFunc(flags, func(s string) string { return variables[s[2:len(s)-1]] })
		}
		for _, directory := range directoryFlags.FindAllStringSubmatch(flags, -1) {
			result = append(result, path.Clean(strings.Trim(directory[1], `"'`)))
		}
	}
	return result
}

// Includes returns what code includes, in order, and each only once.
func Includes(contents []byte) []string {
	var result []string
	for _, match := range includeOf.FindAllSubmatch(contents, -1) {
		result = append(result, string(match[1]))
	}
	slices.Sort(result)
	return slices.Compact(result)
}

// DistributionTarget returns the name of the target for a Python package.
func DistributionTarget(name string) string {
	return "python_" + strings.ToLower(separators.ReplaceAllString(name, "-"))
}
