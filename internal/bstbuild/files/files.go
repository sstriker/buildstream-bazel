// Package files copies and changes files the way that conversions need.
package files

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// SourceTime is what the package source gives all sources.
var SourceTime = time.Unix(946684800, 0)

// CopyContents copies a file, but not its mode.
func CopyContents(from, to string) error {
	return copyFile(from, to, 0o644)
}

// Copy copies a file, including whether it is executable. It creates the directory.
func Copy(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return err
	}
	mode := fs.FileMode(0o644)
	if info.Mode()&0o100 != 0 {
		mode = 0o755
	}
	if err := copyFile(from, to, mode); err != nil {
		return err
	}
	return os.Chmod(to, mode)
}

func copyFile(from, to string, mode fs.FileMode) error {
	if err := os.MkdirAll(path.Dir(to), 0o755); err != nil {
		return err
	}
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(destination, source); err != nil {
		destination.Close()
		return err
	}
	return destination.Close()
}

// CopyTree copies a directory, which may already exist.
func CopyTree(from, to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	return artifact.Walk(from, func(name string, entry fs.DirEntry) error {
		switch {
		case entry.IsDir():
			return os.MkdirAll(to+"/"+name, 0o755)
		case entry.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(from + "/" + name)
			if err != nil {
				return err
			}
			return os.Symlink(target, to+"/"+name)
		}
		return Copy(from+"/"+name, to+"/"+name)
	})
}

// SetTimes gives everything in a directory the modification time of sources.
func SetTimes(root string) error {
	return artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		return os.Chtimes(root+"/"+name, SourceTime, SourceTime)
	})
}

// Equal returns whether files have the same contents.
func Equal(a, b string) (bool, error) {
	first, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	second, err := os.ReadFile(b)
	return bytes.Equal(first, second), err
}

// Visit calls a function for everything in a directory that isn't one itself. It isn't an
// error if there is no such directory.
func Visit(root string, visit func(name string, entry fs.DirEntry) error) error {
	if !artifact.IsDirectory(root) {
		return nil
	}
	return artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return nil
		}
		return visit(name, entry)
	})
}

// WriteProgram writes a script.
func WriteProgram(name, script string) error {
	if err := os.WriteFile(name, []byte(script), 0o755); err != nil {
		return err
	}
	return os.Chmod(name, 0o755)
}
