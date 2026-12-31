package narrow

import (
	"path"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// kind returns a pattern for the files in the same directory that have the same extension.
func kind(name string) string {
	return path.Join(path.Dir(name), "*"+path.Ext(name))
}

// Patterns describes files by their names, or by a pattern like src/*.c if that has all of
// them that exist. Those of GCC would otherwise take thousands of lines.
func Patterns(names, existing []string) []string {
	total, chosen := map[string]int{}, map[string]map[string]bool{}
	for _, name := range existing {
		total[kind(name)]++
	}
	for _, name := range names {
		k := kind(name)
		if chosen[k] == nil {
			chosen[k] = map[string]bool{}
		}
		chosen[k][name] = true
	}
	result := map[string]bool{}
	for k, some := range chosen {
		if len(some) > 1 && len(some) == total[k] {
			result[k] = true
			continue
		}
		for name := range some {
			// It would be a pattern.
			if !strings.Contains(name, "*") {
				result[name] = true
			}
		}
	}
	return artifact.SortedKeys(result)
}

// matches is whether something that Patterns returned describes a file.
func matches(patterns []string, name string) bool {
	return slices.Contains(patterns, name) || slices.Contains(patterns, kind(name))
}
