package lower

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

func finishGeneratorSources(pkg *ir.Package, sourceRoot string) {
	cleanSourcePaths(pkg)
	addProtoImports(pkg, sourceRoot)
}

// cleanSourcePaths removes `..` and empty components from the paths of sources of
// generators, that projects get by passing ${CMAKE_CURRENT_SOURCE_DIR}/../script.py,
// or from variables that end in a slash. Labels can't contain these, nor can the
// package that owns the file be told from such a path.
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
				t.GenruleCmd = strings.ReplaceAll(t.GenruleCmd, src, cleaned)
				src = cleaned
			}
			if !slices.Contains(srcs, src) {
				srcs = append(srcs, src)
			}
		}
		t.Srcs = srcs
	}
}

// addProtoImports adds the files that the .proto sources of generators import.
// CMake projects rarely mention these. Whatever the project doesn't contain, is
// installed by a dependency.
func addProtoImports(pkg *ir.Package, sourceRoot string) {
	for i := range pkg.Targets {
		t := &pkg.Targets[i]
		if t.Kind != ir.KindGenrule || !strings.Contains(t.GenruleCmd, "_out=") {
			continue
		}
		for j := 0; j < len(t.Srcs); j++ {
			if path.Ext(t.Srcs[j]) != ".proto" || strings.ContainsAny(t.Srcs[j], ":@") {
				continue
			}
			content, err := os.ReadFile(filepath.Join(sourceRoot, t.Srcs[j]))
			if err != nil {
				continue
			}
			for _, name := range parseProtoImports(string(content)) {
				if file := findProtoImport(sourceRoot, t.Srcs[j], name); file != "" && !slices.Contains(t.Srcs, file) {
					t.Srcs = append(t.Srcs, file)
				}
			}
		}
	}
}

// findProtoImport looks in the directories above the file that has the import,
// one of which is that of --proto_path.
func findProtoImport(sourceRoot, importer, name string) string {
	for dir := path.Dir(importer); ; dir = path.Dir(dir) {
		if info, err := os.Stat(filepath.Join(sourceRoot, dir, name)); err == nil && info.Mode().IsRegular() {
			return path.Join(dir, name)
		}
		if dir == "." || dir == "/" {
			return ""
		}
	}
}

func isUncleanPath(src string) bool {
	if strings.HasPrefix(src, "//") || strings.HasPrefix(src, "@") {
		return false
	}
	return strings.Contains(src, "/../") || strings.Contains(src, "//")
}
