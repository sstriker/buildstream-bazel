// Command compare-image compares an image that has the output of all create-index actions
// to the one that running all integration commands results in.
//
//	compare-image <image.json> <artifact> <output> [<index>...]
//
// The first argument is what convert-integration writes, next to the directory created.
// The output is a JSON object with a reason for each path that differs. This doesn't
// compare what elements install.
package main

import (
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type file struct {
	Created *string `json:"created"`
	Index   *int    `json:"index"`
	Path    string  `json:"path"`
}

type image struct {
	Directories []string          `json:"directories"`
	Files       map[string]file   `json:"files"`
	Indexes     map[string]file   `json:"indexes"`
	Links       map[string]string `json:"links"`
}

// addIndexes adds what is in directories of which only the action knows the contents.
func (i *image) addIndexes(indexes []*artifact.Artifact) error {
	for location, index := range i.Indexes {
		// Commands ran in a directory that the elements had, or created these.
		source, prefix := indexes[*index.Index], strings.Trim(index.Path, "/")+"/"
		paths, err := source.Files()
		if err != nil {
			return err
		}
		for _, name := range paths {
			if relative, ok := strings.CutPrefix(name, prefix); ok {
				i.Files[location+"/"+relative] = file{Index: index.Index, Path: name}
			}
		}
		for name, target := range source.Links {
			if relative, ok := strings.CutPrefix(name, prefix); ok {
				i.Links[location+"/"+relative] = target
			}
		}
		for _, name := range source.Directories {
			if relative, ok := strings.CutPrefix(name, prefix); ok {
				i.Directories = append(i.Directories, location+"/"+relative)
			}
		}
	}
	return nil
}

func setOf(names []string) map[string]bool {
	result := map[string]bool{}
	for _, name := range names {
		result[name] = true
	}
	return result
}

// comparePaths adds the ones that only one of both has.
func comparePaths[A, B any](result map[string]string, found map[string]A, expected map[string]B, kind string) {
	for name := range expected {
		if _, ok := found[name]; !ok {
			result[name] = "missing " + kind
		}
	}
	for name := range found {
		if _, ok := expected[name]; !ok {
			result[name] = "extra " + kind
		}
	}
}

func differences(i *image, created string, a *artifact.Artifact, indexes []*artifact.Artifact) (map[string]string, error) {
	if err := i.addIndexes(indexes); err != nil {
		return nil, err
	}
	paths, err := a.Files()
	if err != nil {
		return nil, err
	}
	result, expected := map[string]string{}, setOf(paths)
	comparePaths(result, i.Files, expected, "file")
	comparePaths(result, i.Links, a.Links, "symlink")
	comparePaths(result, setOf(i.Directories), setOf(a.Directories), "directory")
	for name, target := range i.Links {
		if other, ok := a.Links[name]; ok && other != target {
			result[name] = "target of symlink"
		}
	}
	for name, f := range i.Files {
		source, by := "", ""
		switch {
		case !expected[name]:
			continue
		case f.Created != nil:
			source, by = created+"/"+*f.Created, "a command"
		case f.Index != nil:
			source, by = indexes[*f.Index].Path+"/files/"+strings.Trim(f.Path, "/"), "an action"
		default:
			continue
		}
		same, err := files.Equal(source, a.Path+"/files/"+name)
		if err != nil {
			return nil, err
		}
		if !same {
			result[name] = "contents, by " + by
		}
	}
	return result, nil
}

func compare(imagePath, artifactPath, output string, indexPaths []string) error {
	i := &image{}
	if err := pyjson.ReadFile(imagePath, i); err != nil {
		return err
	}
	a, err := artifact.Load(artifactPath)
	if err != nil {
		return err
	}
	var indexes []*artifact.Artifact
	for _, name := range indexPaths {
		index, err := artifact.Load(name)
		if err != nil {
			return err
		}
		indexes = append(indexes, index)
	}
	result, err := differences(i, path.Dir(imagePath)+"/created", a, indexes)
	if err != nil {
		return err
	}
	return pyjson.WriteFile(output, result)
}

func main() {
	program.Main(func(*os.File) error {
		if len(os.Args) < 4 {
			return fmt.Errorf("usage: %s <image.json> <artifact> <output> [<index>...]", os.Args[0])
		}
		return compare(os.Args[1], os.Args[2], os.Args[3], os.Args[4:])
	})
}
