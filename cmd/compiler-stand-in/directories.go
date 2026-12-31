package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// listFrom is how many files to look for in a directory before listing it instead.
const listFrom = 8

// directories tells which files exist. Projects like the C library have the compiler search
// dozens of directories for each of hundreds of headers. Asking the system about all of
// these takes as long as compiling does, so this lists the directories instead.
type directories struct {
	known map[string]*directory
	// resolved has the paths of directories without symbolic links.
	resolved map[string]string
}

type directory struct {
	lookups int
	// entries is nil until it's listed.
	entries map[string]fs.FileMode
	missing bool
}

// isFile returns whether a directory has a regular file, or a link to one. The name can have
// others in it.
func (d *directories) isFile(parent, name string) bool {
	if strings.Contains(name, "..") {
		// That depends on directories that this leaves again.
		return isRegularFile(parent + "/" + name)
	}
	parts := strings.Split(filepath.Clean(name), "/")
	for i, part := range parts {
		mode, listed := d.lookUp(parent, part)
		path := parent + "/" + part
		switch {
		case !listed || listed && mode&fs.ModeSymlink != 0:
			return isRegularFile(path + strings.Join(append([]string{""}, parts[i+1:]...), "/"))
		case i == len(parts)-1:
			return mode.IsRegular()
		case !mode.IsDir():
			return false
		}
		parent = path
	}
	return false
}

// missingEntry isn't the mode of any file.
const missingEntry = fs.ModeIrregular

// lookUp returns the type of an entry, or whether the directory isn't listed yet.
func (d *directories) lookUp(path, name string) (mode fs.FileMode, listed bool) {
	found := d.known[path]
	if found == nil {
		if d.known == nil {
			d.known = map[string]*directory{}
		}
		found = &directory{}
		d.known[path] = found
	}
	if found.lookups++; found.lookups < listFrom && found.entries == nil {
		return 0, false
	}
	if found.entries == nil && !found.missing {
		found.list(path)
	}
	if found.missing {
		return missingEntry, true
	}
	mode, ok := found.entries[name]
	if !ok {
		return missingEntry, true
	}
	return mode, true
}

func (d *directory) list(path string) {
	// The other flag tells --out-processes of build-tracer to disregard this.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOCTTY, 0)
	if err != nil {
		d.missing = true
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	d.missing = err != nil
	d.entries = make(map[string]fs.FileMode, len(entries))
	for _, e := range entries {
		d.entries[e.Name()] = e.Type()
	}
}

func isRegularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// resolve returns the path of a file without symbolic links.
func (d *directories) resolve(path string) (string, error) {
	parent, name := filepath.Split(path)
	resolved, ok := d.resolved[parent]
	if !ok {
		var err error
		if resolved, err = filepath.EvalSymlinks(parent); err != nil {
			return "", err
		}
		if d.resolved == nil {
			d.resolved = map[string]string{}
		}
		d.resolved[parent] = resolved
	}
	path = filepath.Join(resolved, name)
	_, err := os.Readlink(path)
	if errors.Is(err, syscall.EINVAL) {
		// It isn't a link.
		return path, nil
	}
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}
