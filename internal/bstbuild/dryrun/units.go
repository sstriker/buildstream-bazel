package dryrun

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/binaries"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/units"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// marked matches what narrow-sources leaves of a source, which has its name.
var marked = regexp.MustCompile(regexp.QuoteMeta(artifact.Marker) + `(.+?)(?: \*/)?\n`)

// convertToUnits writes the units of the element and its interface, instead of BUILD files.
func (d *dryRun) convertToUnits() error {
	if err := d.restoreRecorded(); err != nil {
		return err
	}
	writer, err := d.newWriter()
	if err != nil {
		return err
	}
	if d.Options.Programs != nil && d.Options.Programs.Identifiers != "" {
		var found identifiers
		if err := pyjson.ReadFile(d.Options.Programs.Identifiers, &found); err != nil {
			return err
		}
		writer.Known = found.known()
	}
	d.Stage.Forget()
	result, err := d.CollectInstalled()
	if err != nil {
		return err
	}
	installed, err := result.Files()
	if err != nil {
		return err
	}
	for _, name := range installed {
		if err := d.addInstalled(writer, result, name); err != nil {
			return err
		}
	}
	uses := map[string]bool{}
	for name, file := range writer.Index.Files {
		if file.Element != "" && bstbuild.LibraryName(name) != "" {
			uses[file.Element] = true
		}
	}
	return errors.Join(writer.Close(), result.Write(artifact.SortedKeys(uses)))
}

func (d *dryRun) newWriter() (*units.Writer, error) {
	scripts, err := d.addExportedSymbols()
	if err != nil {
		return nil, err
	}
	prefix := artifact.Follow(d.Stage.Root, d.Element.BuildRoot) + "/"
	writer, err := units.NewWriter(d.Output+"/units", d.Directory+"/state", d.Element.BuildRoot, func(name string) (units.File, error) {
		return d.locateFile(prefix, name)
	})
	if err == nil {
		writer.Replaced = scripts
	}
	return writer, err
}

// addInstalled empties a file if it is a placeholder.
func (d *dryRun) addInstalled(writer *units.Writer, result *introspect.Interface, name string) error {
	full := result.Directory + "/files/" + name
	isCompiled, err := binaries.IsCompiled(full)
	if err != nil {
		return err
	}
	if !isCompiled {
		source, err := d.sourceOf(full)
		if err != nil || source == "" {
			return errors.Join(err, replaceInFile(full, libtoolLine, ""))
		}
		result.Placeholders[name] = "file"
		writer.Index.Installed[name] = units.Installed{Source: source}
		return os.Truncate(full, 0)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return err
	}
	if !units.Markers.Match(data) {
		// A program that the build ran, or in a language that the stand-in doesn't know.
		return nil
	}
	if strings.HasPrefix(name, "usr/lib/debug/") {
		// Artifacts of targets don't have these either.
		return os.Remove(full)
	}
	result.Placeholders[name] = kindOf(name, data)
	if err := writer.AddInstalled(name, data); err != nil {
		return err
	}
	return os.Truncate(full, 0)
}

// sourceOf returns the name of the source that a file is a copy of, if only the name is there.
func (d *dryRun) sourceOf(full string) (string, error) {
	data, err := readUncompressed(full)
	if err != nil {
		return "", err
	}
	match := marked.FindSubmatch(data)
	if match == nil || !d.narrowed[string(match[1])] {
		return "", nil
	}
	name := string(match[1])
	original, err := os.ReadFile(d.original(name))
	if err != nil {
		return "", err
	}
	if string(original) != string(data) {
		return "", fmt.Errorf("%s got installed with changes", name)
	}
	return name, nil
}

// locateFile returns where a file is from that a recipe refers to.
func (d *dryRun) locateFile(prefix, name string) (units.File, error) {
	resolved := artifact.Follow(d.Stage.Root, name)
	full := d.Stage.Root + "/" + resolved
	if !artifact.IsFile(full) {
		return units.File{}, fmt.Errorf("%s is no longer there", name)
	}
	source, isSource := strings.CutPrefix(resolved, prefix)
	if !isSource {
		if element, file := d.Origin(resolved); element != "" {
			return units.File{Element: element, Path: file}, nil
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return units.File{}, err
		}
		digest := units.Digest(data)
		return units.File{Contents: digest}, files.CopyContents(full, d.Output+"/units/contents/"+digest)
	}
	if original := d.original(source); artifact.IsFile(original) {
		if same, err := files.Equal(full, original); same || err != nil {
			return units.File{Source: source}, err
		}
	}
	return units.File{Generated: source}, files.CopyContents(full, d.Output+"/units/generated/"+source)
}
