package lower

import (
	"path"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// cleanSourcePaths removes `..` from the paths of sources of generators, that
// projects get by passing ${CMAKE_CURRENT_SOURCE_DIR}/../script.py. Labels can't
// contain it, nor can the package that owns the file be told from it.
func cleanSourcePaths(pkg *ir.Package) {
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		if t.Kind != ir.KindGenrule || !slices.ContainsFunc(t.Srcs, isUncleanPath) {
			continue
		}
		var srcs []string
		for _, src := range t.Srcs {
			if isUncleanPath(src) {
				cleaned := path.Clean(src)
				t.GenruleCmd = strings.NewReplacer(
					"$(location "+src+")", "$(location "+cleaned+")",
					"$(execpath "+src+")", "$(execpath "+cleaned+")",
				).Replace(t.GenruleCmd)
				src = cleaned
			}
			if !slices.Contains(srcs, src) {
				srcs = append(srcs, src)
			}
		}
		t.Srcs = srcs
	}
}

func isUncleanPath(src string) bool {
	return strings.Contains(src, "/../") && !strings.HasPrefix(src, "//") && !strings.HasPrefix(src, "@")
}
