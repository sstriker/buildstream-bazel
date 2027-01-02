package bstbuild

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// These are for programs that find out about a sandbox, instead of building an element.

// Temporary returns the path of the directory that is /tmp in the sandbox.
func (b *Build) Temporary() string {
	return b.temporary
}

// AddProgram copies a program to /tmp of the sandbox.
func (b *Build) AddProgram(from string) error {
	return copyProgram(from, b.temporary+"/"+path.Base(from))
}

// Require has the build end if any of the elements is there as an interface.
func (b *Build) Require(elements map[string]bool) error {
	return b.interfaces.check(b, elements)
}

// RunTracked is like Run, for a command that reads libraries instead of just loading
// these. It has no result if it uses any placeholder.
func (b *Build) RunTracked(command string, environment map[string]string, directory string) error {
	if len(b.interfaces.files) == 0 {
		return b.execute(command, environment, directory, nil)
	}
	if err := copyProgram(b.paths.Tracer, b.temporary+"/build-tracer"); err != nil {
		return err
	}
	const trace = "tracked.trace"
	return b.interfaces.runTraced(b, command, environment, directory, []string{
		"/tmp/build-tracer", "--out", "/tmp/" + trace, "--out-reads", "/tmp/reads.json",
		"--source-root", "/nonexistent", "--",
	}, trace)
}

// TrackNarrowed has headers that an interface doesn't have the contents of count as
// placeholders too. Those are for configuring, which rarely needs these.
func (b *Build) TrackNarrowed(owners map[string]string) error {
	for file, name := range owners {
		full := b.Stage.Root + file
		a := b.Artifacts[name]
		if a == nil || a.Interface == nil || a.Built || b.interfaces.files.get(full) != "" {
			continue
		}
		info, err := os.Lstat(full)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || !bytes.HasPrefix(firstBytes(full, int64(len(artifact.Marker))), []byte(artifact.Marker)) {
			continue
		}
		if err := errors.Join(
			replace(full, "#error placeholder of "+name+"\n", 0o644),
			b.interfaces.files.add(full, name),
		); err != nil {
			return err
		}
	}
	return nil
}

// Owners returns the element that each file and link in the sandbox is from, by path.
// It doesn't have those that commands wrote.
func (b *Build) Owners() (map[string]string, error) {
	origins := fileNames{}
	links := map[string]string{}
	for _, name := range artifact.SortedKeys(b.Artifacts) {
		a := b.Artifacts[name]
		files, err := a.Files()
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			if id, ok := Identify(a.Path + "/files/" + file); ok && origins[id] == "" {
				origins[id] = name
			}
		}
	}
	if err := b.everywhere(func(location, name string) error {
		for link := range b.Artifacts[name].Links {
			// Its directory can be a link too, such as /lib.
			full, err := b.Stage.Locate(strings.TrimRight(location, "/") + "/" + link)
			if err != nil {
				return err
			}
			links[full] = name
		}
		return nil
	}); err != nil {
		return nil, err
	}
	result := map[string]string{}
	return result, artifact.Walk(b.Stage.Root, func(file string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		full := b.Stage.Root + "/" + file
		name := links[full]
		if entry.Type()&fs.ModeSymlink == 0 {
			if name = b.interfaces.files.get(full); name == "" {
				name = origins.get(full)
			}
		}
		if name != "" {
			result["/"+file] = name
		}
		return nil
	})
}

// Filter is the [Kind] of filter elements.
func Filter(b *Build, result string) (string, error) {
	return b.buildFilter(result)
}
