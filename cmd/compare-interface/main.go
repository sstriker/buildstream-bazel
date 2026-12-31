// Command compare-interface compares the interface of an element to what it installs.
//
//	compare-interface <interface> <artifact> <output>
//
// Elements that get built with an interface of another should have the same result as with
// its artifact. That is the case if both have the same files, and the ones that aren't
// placeholders are identical. The output is a JSON list of the paths of which that isn't
// true. Files with debugging information aren't in interfaces, as nothing builds with these.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const debug = "usr/lib/debug/"

// content is what should be the same of a path.
type content struct {
	kind       string
	target     string
	data       string
	executable bool
}

func contents(a *artifact.Artifact, placeholders map[string]string) (map[string]content, error) {
	result := map[string]content{}
	add := func(name string, c content) {
		if !strings.HasPrefix(name+"/", debug) {
			result[name] = c
		}
	}
	for _, name := range a.Directories {
		add(name, content{kind: "directory"})
	}
	for name, target := range a.Links {
		add(name, content{kind: "link", target: target})
	}
	files, err := a.Files()
	if err != nil {
		return nil, err
	}
	for _, name := range files {
		if strings.HasPrefix(name, debug) {
			continue
		}
		full := a.Path + "/files/" + name
		info, err := os.Stat(full)
		if err != nil {
			return nil, err
		}
		c := content{kind: "file", executable: info.Mode()&0o111 != 0}
		if placeholders[name] == "" {
			data, err := os.ReadFile(full)
			if err != nil {
				return nil, err
			}
			c.data = string(data)
		}
		add(name, c)
	}
	return result, nil
}

func differences(interfacePath, artifactPath string) ([]string, error) {
	found, err := artifact.Load(interfacePath)
	if err != nil {
		return nil, err
	}
	if found.Interface == nil {
		return nil, fmt.Errorf("%s is not an interface", interfacePath)
	}
	expected, err := artifact.Load(artifactPath)
	if err != nil {
		return nil, err
	}
	a, err := contents(expected, found.Interface.Placeholders)
	if err != nil {
		return nil, err
	}
	b, err := contents(found, found.Interface.Placeholders)
	if err != nil {
		return nil, err
	}
	result := map[string]bool{}
	for name := range a {
		result[name] = a[name] != b[name]
	}
	for name := range b {
		result[name] = a[name] != b[name]
	}
	// Only one of them may list the parents of what is excluded.
	delete(result, "usr")
	delete(result, "usr/lib")
	for name, differs := range result {
		if !differs {
			delete(result, name)
		}
	}
	return artifact.SortedKeys(result), nil
}

func main() {
	program.Main(func(*os.File) error {
		if len(os.Args) != 4 {
			return fmt.Errorf("usage: %s <interface> <artifact> <output>", os.Args[0])
		}
		result, err := differences(os.Args[1], os.Args[2])
		if err != nil {
			return err
		}
		return pyjson.WriteFile(os.Args[3], result)
	})
}
