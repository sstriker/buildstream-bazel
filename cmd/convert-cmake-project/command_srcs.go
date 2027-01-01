package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/readpaths"
)

// writeCommandSrcs declares the files of CommandSrcs, with a target in each package that
// has some. addCommandSrcs then uses these.
func (c *conversion) writeCommandSrcs() error {
	c.commandSrcs = map[string][]string{}
	for i, text := range artifact.SortedKeys(c.CommandSrcs) {
		var patterns readpaths.Patterns
		for _, pattern := range c.CommandSrcs[text] {
			patterns.Rules = append(patterns.Rules, readpaths.Rule{Include: true, Pattern: pattern})
		}
		packages, err := c.filesByPackage(&patterns)
		if err != nil {
			return err
		}
		if len(packages) == 0 {
			return fmt.Errorf("command_srcs of %q match no files", text)
		}
		name := fmt.Sprintf("command_srcs_%d", i)
		for _, directory := range artifact.SortedKeys(packages) {
			file, err := os.OpenFile(filepath.Join(c.root, directory, buildfile.Name), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(file, "\nfilegroup(\n    name = %s,\n    srcs = %s,\n    visibility = [\"//visibility:public\"],\n)\n",
				buildfile.Quote(name), buildfile.QuoteList(packages[directory]))
			if err := errors.Join(err, file.Close()); err != nil {
				return err
			}
			c.commandSrcs[text] = append(c.commandSrcs[text], "//"+path.Join(c.project, directory)+":"+name)
		}
	}
	return nil
}

// filesByPackage returns the files of the project that match, by the directory of the
// package that each is in.
func (c *conversion) filesByPackage(patterns *readpaths.Patterns) (map[string][]string, error) {
	result := map[string][]string{}
	err := filepath.WalkDir(c.root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, err := filepath.Rel(c.root, name)
		if err != nil || !patterns.Match(relative) {
			return err
		}
		directory := path.Dir(relative)
		for directory != "." && !artifact.IsFile(filepath.Join(c.root, directory, buildfile.Name)) {
			directory = path.Dir(directory)
		}
		if directory != "." {
			relative = strings.TrimPrefix(relative, directory+"/")
		}
		result[directory] = append(result[directory], relative)
		return nil
	})
	return result, err
}

func (c *conversion) addCommandSrcs(lines buildfile.Lines) error {
	return commands(lines, func(line, begin, end int) {
		for _, text := range artifact.SortedKeys(c.commandSrcs) {
			if strings.Contains(lines[line], text) {
				lines.AddTo(begin, end, "srcs", c.commandSrcs[text]...)
			}
		}
	})
}
