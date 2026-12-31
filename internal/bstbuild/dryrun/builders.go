package dryrun

import (
	"bytes"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// builders tells which target builds a file that got installed.
type builders struct {
	// all has labels by the path of what they create.
	all map[string]string
	// byRecipe has labels by what placeholders consist of. Commands may have moved or
	// stripped these since.
	byRecipe map[string]string
	// byName has them by the name of the file, unless there are several. Libtool links
	// some libraries again to install these, with other options.
	byName map[string]string
}

func recipesOf(name string) (string, error) {
	data, err := os.ReadFile(name)
	if err != nil {
		return "", err
	}
	found := map[string]bool{}
	for _, match := range recipe.FindAllSubmatch(data, -1) {
		found[string(match[1])] = true
	}
	return strings.Join(artifact.SortedKeys(found), " "), nil
}

// builders returns those for the targets of the conversion.
func (d *dryRun) builders() (*builders, error) {
	var targets map[string]string
	if err := pyjson.ReadFile(d.Directory+"/targets.json", &targets); err != nil {
		return nil, err
	}
	result := &builders{targets, map[string]string{}, map[string]string{}}
	var ambiguous []string
	for _, output := range artifact.SortedKeys(targets) {
		label, name := targets[output], path.Base(output)
		if other := result.byName[name]; other != "" && other != label {
			ambiguous = append(ambiguous, name)
		}
		result.byName[name] = label
		if recipes := d.recipes[output]; recipes != "" {
			result.byRecipe[recipes] = label
		}
	}
	for _, name := range slices.Compact(ambiguous) {
		delete(result.byName, name)
	}
	return result, nil
}

// add determines the target of a file of an interface, before that gets emptied.
func (b *builders) add(result *introspect.Interface, name string) error {
	if strings.Contains(name, "/debug/") {
		return nil
	}
	recipes, err := recipesOf(result.Directory + "/files/" + name)
	if err != nil {
		return err
	}
	label := b.byRecipe[recipes]
	if label == "" {
		label = b.byName[path.Base(name)]
	}
	if label != "" {
		result.Targets[name] = label
	}
	return nil
}

// findWanted determines which files got installed that a stand-in for a tool wrote.
func (d *dryRun) findWanted() error {
	root, err := d.InstallRoot()
	if err != nil {
		return err
	}
	d.wanted = map[string]string{}
	sizes := map[int64]bool{}
	if err := files.Visit(root, func(name string, entry fs.DirEntry) error {
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := readUncompressed(root + "/" + name)
		if err == nil && bytes.Contains(data, []byte(generated)) {
			d.wanted[string(data)] = ""
			sizes[int64(len(data))] = true
		}
		return err
	}); err != nil || len(sizes) == 0 {
		return err
	}
	return files.Visit(d.root, func(name string, entry fs.DirEntry) error {
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !sizes[info.Size()] {
			return err
		}
		data, err := os.ReadFile(d.root + "/" + name)
		if other, ok := d.wanted[string(data)]; ok && (other == "" || name < other) {
			d.wanted[string(data)] = name
		}
		return err
	})
}
