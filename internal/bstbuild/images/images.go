// Package images has types of elements that combine the results of many others.
package images

import (
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// Kinds has the function for each type.
var Kinds = map[string]bstbuild.Kind{
	"collect_integration": collectIntegration,
	"compose":             compose,
	"flatpak_image":       flatpakImage,
}

func isActualDirectory(name string) bool {
	info, err := os.Lstat(name)
	return err == nil && info.IsDir()
}

// merge moves the contents of a directory into another.
func merge(source, destination string) error {
	if !artifact.IsDirectory(source) {
		return nil
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		full, target := source+"/"+entry.Name(), destination+"/"+entry.Name()
		if isActualDirectory(full) && artifact.IsDirectory(target) {
			if err := merge(full, target); err != nil {
				return err
			}
			continue
		}
		if artifact.Exists(target) {
			if err := os.Remove(target); err != nil {
				return err
			}
		}
		if err := os.Rename(full, target); err != nil {
			return err
		}
	}
	return nil
}

func listing(root string) (map[string]bool, error) {
	result := map[string]bool{}
	err := artifact.Walk(root, func(name string, _ fs.DirEntry) error {
		result[name] = true
		return nil
	})
	return result, err
}

func collectIntegration(b *bstbuild.Build, result string) (string, error) {
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	full, err := tree.Locate(b.Element.Path)
	if err != nil {
		return "", err
	}
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -e\n\n")
	for _, location := range b.Element.Layout {
		for _, name := range location.Elements {
			commands := b.Artifacts[name].IntegrationCommands()
			if len(commands) == 0 {
				continue
			}
			fmt.Fprintf(&script, "# integration commands from %s\n", name)
			for _, command := range commands {
				script.WriteString(command + "\n\n")
			}
		}
	}
	return result, os.WriteFile(full, []byte(script.String()), 0o755)
}

func compose(b *bstbuild.Build, result string) (string, error) {
	e := b.Element
	before, after := map[string]bool{}, map[string]bool{}
	if e.Integrate {
		if err := b.StageDependencies(); err != nil {
			return "", err
		}
		if len(e.Include) == 0 && len(e.Exclude) == 0 && e.IncludeOrphans {
			return b.Stage.Root, b.Integrate()
		}
		var err error
		if before, err = listing(b.Stage.Root); err != nil {
			return "", err
		}
		if err := b.Integrate(); err != nil {
			return "", err
		}
		if after, err = listing(b.Stage.Root); err != nil {
			return "", err
		}
	}
	// What dependencies install, plus what integration commands add.
	tree, err := artifact.NewTree(result)
	if err != nil {
		return "", err
	}
	for _, location := range e.Layout {
		for _, name := range location.Elements {
			a := b.Artifacts[name]
			selected, err := a.Filter(e.Include, e.Exclude, e.IncludeOrphans)
			if err != nil {
				return "", err
			}
			if err := a.Stage(tree, "/", func(name string) bool {
				return selected(name) && (!before[name] || after[name])
			}); err != nil {
				return "", err
			}
		}
	}
	for _, name := range artifact.SortedKeys(after) {
		if err := addChanged(b.Stage.Root, tree, name, before[name]); err != nil {
			return "", err
		}
	}
	return result, nil
}

// addChanged adds a path of the sandbox if integration commands created or
// changed it.
func addChanged(root string, tree *artifact.Tree, name string, existed bool) error {
	source, err := os.Lstat(root + "/" + name)
	if err != nil {
		return err
	}
	existing, err := os.Lstat(tree.Root + "/" + name)
	exists := err == nil
	if existed && !exists {
		return nil
	}
	if source.IsDir() {
		_, err := tree.Directory(name)
		return err
	}
	if exists && os.SameFile(source, existing) {
		return nil
	}
	full, err := tree.Replace(name)
	if err != nil || full == "" {
		return err
	}
	return os.Rename(root+"/"+name, full)
}

const (
	everything = "/buildstream/allfiles"
	install    = "/buildstream/install"
)

func flatpakImage(b *bstbuild.Build, _ string) (string, error) {
	e := b.Element
	if err := stageFlatpak(b); err != nil {
		return "", err
	}
	for _, name := range []string{"/proc", "/dev", "/tmp", everything, install + "/files"} {
		if _, err := b.Stage.Directory(name); err != nil {
			return "", err
		}
	}
	for _, component := range e.ComponentIDs {
		if err := b.Run(strings.Join([]string{
			"appstreamcli", "compose", "--components", component, "--result-root", install,
			"--prefix", e.Directory, "--data-dir", everything + e.Directory + "/share",
			"--origin", component, everything,
		}, " "), artifact.Environment(e.Public), "/"); err != nil {
			return "", err
		}
	}
	b.Stage.Forget()
	root, err := b.Stage.Directory(install)
	if err != nil {
		return "", err
	}
	source, err := b.Stage.Directory(everything)
	if err != nil {
		return "", err
	}
	root, source = b.Stage.Root+"/"+root, b.Stage.Root+"/"+source
	if e.ComponentType == "application" {
		if err := os.MkdirAll(root+"/export", 0o755); err != nil {
			return "", err
		}
	}
	var metadata strings.Builder
	for _, section := range artifact.SortedKeys(e.Metadata) {
		values := e.Metadata[section]
		if strings.HasPrefix(section, "Extension ") {
			if err := os.MkdirAll(root+"/files/"+values["directory"], 0o755); err != nil {
				return "", err
			}
		}
		fmt.Fprintf(&metadata, "[%s]\n", section)
		for _, key := range artifact.SortedKeys(values) {
			fmt.Fprintf(&metadata, "%s = %s\n", key, values[key])
		}
		metadata.WriteString("\n")
	}
	if err := merge(source+"/"+strings.Trim(e.Directory, "/"), root+"/files"); err != nil {
		return "", err
	}
	if e.ComponentType == "runtime" {
		if err := merge(source+"/etc", root+"/files/etc"); err != nil {
			return "", err
		}
	}
	return root, os.WriteFile(root+"/metadata", []byte(metadata.String()), 0o644)
}

func stageFlatpak(b *bstbuild.Build) error {
	e := b.Element
	for _, location := range e.Layout {
		for _, name := range location.Elements {
			a := b.Artifacts[name]
			var selected func(string) bool
			if location.Directory == everything && len(e.Include)+len(e.Exclude) > 0 {
				var err error
				if selected, err = a.Filter(e.Include, e.Exclude, true); err != nil {
					return err
				}
			}
			if err := a.Stage(b.Stage, location.Directory, selected); err != nil {
				return err
			}
		}
	}
	return nil
}
