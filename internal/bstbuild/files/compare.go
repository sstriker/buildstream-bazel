package files

import (
	"io/fs"
	"maps"
	"os"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// Contents returns the contents of all files in a directory, by name, and what links refer
// to. It can also be a single file, whose name is empty. There are none if it doesn't exist.
func Contents(directory string) (map[string]string, error) {
	result := map[string]string{}
	info, err := os.Stat(directory)
	if os.IsNotExist(err) {
		return result, nil
	} else if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		data, err := os.ReadFile(directory)
		result[""] = string(data)
		return result, err
	}
	return result, artifact.Walk(directory, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		full := directory + "/" + name
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			result[name] = "link to " + target
			return err
		}
		data, err := os.ReadFile(full)
		result[name] = string(data)
		return err
	})
}

// Different returns the names of files that aren't the same in two directories.
func Different(first, second string) ([]string, error) {
	a, err := Contents(first)
	if err != nil {
		return nil, err
	}
	b, err := Contents(second)
	if err != nil {
		return nil, err
	}
	all := maps.Clone(a)
	maps.Copy(all, b)
	var result []string
	for _, name := range slices.Sorted(maps.Keys(all)) {
		x, isFirst := a[name]
		if y, isSecond := b[name]; isFirst != isSecond || x != y {
			result = append(result, name)
		}
	}
	return result, nil
}
