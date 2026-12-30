// stage-go-mod-vendor stages sources of the kind go_mod_vendor of
// buildstream-plugins-community, which mimics "go mod vendor". See
// internal/bstbuild/source for its arguments.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/source"
)

type module struct {
	Module  string `json:"module"`
	Version string `json:"version"`
}

type modules struct {
	Files []module `json:"files"`
}

func main() {
	var description modules
	source.Program(&description, func(_ *source.Stager, download, destination string) error {
		return vendor(description.Files, download, destination)
	})
}

// goMod is what matters of a go.mod file.
type goMod struct {
	explicit map[string]bool
	// replaced has the modules that others are in place of.
	replaced map[module]module
}

func readGoMod(path string) (*goMod, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	result := &goMod{map[string]bool{}, map[module]module{}}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) > 1 && strings.HasPrefix(fields[1], "v") {
			result.explicit[fields[0]] = true
		}
		if len(fields) > 3 && fields[0] == "replace" {
			// replace <module> <version> => <module> <version>
			if len(fields) != 6 {
				return nil, errors.New("unsupported replace directive in go.mod")
			}
			result.replaced[module{fields[4], fields[5]}] = module{fields[1], fields[2]}
		}
	}
	return result, nil
}

func vendor(files []module, download, destination string) error {
	mod, err := readGoMod(destination + "/go.mod")
	if err != nil {
		return err
	}
	vendor := destination + "/vendor"
	if err := os.MkdirAll(vendor, 0o755); err != nil {
		return err
	}
	var output strings.Builder
	for i, m := range files {
		original, ok := mod.replaced[m]
		if !ok {
			original = m
		}
		directory := vendor + "/" + original.Module
		if err := source.Unzip(fmt.Sprintf("%s/%d/file", download, i), directory, m.Module+"@"+m.Version+"/", false); err != nil {
			return err
		}
		if mod.explicit[original.Module] {
			fmt.Fprintf(&output, "# %s %s", original.Module, original.Version)
			if original != m {
				fmt.Fprintf(&output, " => %s %s", m.Module, m.Version)
			}
			fmt.Fprintf(&output, "\n## explicit%s\n", goVersion(directory))
		} else {
			fmt.Fprintf(&output, "# %s\n", m.Module)
		}
		if err := listPackages(&output, vendor, directory); err != nil {
			return err
		}
	}
	list, err := os.OpenFile(vendor+"/modules.txt", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = list.WriteString(output.String())
	return errors.Join(err, list.Close())
}

func goVersion(directory string) string {
	data, _ := os.ReadFile(directory + "/go.mod")
	for line := range strings.Lines(string(data)) {
		if strings.HasPrefix(line, "go ") {
			return "; " + strings.TrimRight(line, "\r\n")
		}
	}
	return ""
}

// listPackages lists directories in the order of Python's os.walk().
func listPackages(output *strings.Builder, vendor, directory string) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		return !artifact.IsDirectory(directory+"/"+e.Name()) && (e.Name() == "go.mod" || strings.HasSuffix(e.Name(), ".go"))
	}) {
		relative, err := filepath.Rel(vendor, directory)
		if err != nil {
			return err
		}
		output.WriteString(relative + "\n")
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := listPackages(output, vendor, directory+"/"+entry.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}
