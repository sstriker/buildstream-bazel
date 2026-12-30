package main

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// inputs is everything that matches the patterns of what a program reads, with
// what is needed to put it in another root directory. Paths have no symlinks.
type inputs struct {
	Directories map[string]bool `json:"directories"`
	// Files tells which file each is, as commands that follow can move these.
	Files map[string]input `json:"files"`
	// Links has the targets of symlinks.
	Links map[string]string `json:"links"`

	copies  string
	visited map[string]bool
	// placeholders has the paths of what earlier invocations wrote.
	placeholders map[identity]string
}

// identity tells whether a file is the same, even if it has been moved.
type identity struct {
	Device   uint64 `json:"device"`
	Inode    uint64 `json:"inode"`
	Modified int64  `json:"modified"`
}

func identify(info fs.FileInfo) identity {
	status, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		panic("no information about " + info.Name())
	}
	return identity{Device: uint64(status.Dev), Inode: status.Ino, Modified: info.ModTime().UnixNano()}
}

type input struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	// Placeholder is the original path if this program wrote it.
	Placeholder string `json:"placeholder,omitempty"`
	// Copy is the name of a copy. Files of artifacts don't have one, which are
	// links. Those that commands create do, as these can disappear.
	Copy string `json:"copy,omitempty"`
}

// findInputs returns what matches absolute patterns, which is nil if there is
// no directory for copies.
func findInputs(copies string, patterns []string, placeholders map[identity]string) (*inputs, error) {
	if _, err := os.Stat(copies); err != nil {
		return nil, nil
	}
	in := &inputs{
		Directories: map[string]bool{}, Files: map[string]input{}, Links: map[string]string{},
		copies: copies, visited: map[string]bool{}, placeholders: placeholders,
	}
	for _, pattern := range patterns {
		if err := in.expand("/", strings.Split(strings.Trim(pattern, "/"), "/")); err != nil {
			return nil, err
		}
	}
	return in, nil
}

// expand adds what matches the remaining components of a pattern in a directory.
func (in *inputs) expand(directory string, pattern []string) error {
	key := directory + "\x00" + strings.Join(pattern, "/")
	if in.visited[key] {
		return nil
	}
	in.visited[key] = true
	component, rest := pattern[0], pattern[1:]
	if component == "**" {
		in.Directories[directory] = true
		if len(rest) > 0 {
			if err := in.expand(directory, rest); err != nil {
				return err
			}
		}
	}
	names := []string{component}
	if strings.ContainsAny(component, "*?[") {
		entries, err := os.ReadDir(directory)
		if err != nil {
			return err
		}
		names = nil
		for _, entry := range entries {
			matched, err := path.Match(component, entry.Name())
			if err != nil {
				return err
			}
			if matched || component == "**" {
				names = append(names, entry.Name())
			}
		}
	}
	for _, name := range names {
		if err := in.add(filepath.Join(directory, name), component == "**", pattern); err != nil {
			return err
		}
	}
	return nil
}

// add handles a path that matches the first component of a pattern.
func (in *inputs) add(name string, recursive bool, pattern []string) error {
	resolved, info, err := in.resolve(name)
	if err != nil || info == nil {
		return err
	}
	rest := pattern[1:]
	switch {
	case info.IsDir() && recursive:
		return in.expand(resolved, pattern)
	case info.IsDir() && len(rest) > 0:
		return in.expand(resolved, rest)
	case info.IsDir():
		in.Directories[resolved] = true
	case info.Mode().IsRegular() && len(rest) == 0:
		return in.addFile(resolved, info)
	}
	return nil
}

// resolve follows symlinks, and adds these. If there is no such file, the
// second result is nil.
func (in *inputs) resolve(name string) (string, fs.FileInfo, error) {
	remaining, resolved := strings.Split(name, "/"), "/"
	var info fs.FileInfo
	for links := 0; len(remaining) > 0; {
		component := remaining[0]
		remaining = remaining[1:]
		// Join() handles the others, as what precedes has no symlinks.
		full := filepath.Join(resolved, component)
		var err error
		if info, err = os.Lstat(full); errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return "", nil, nil
		} else if err != nil {
			return "", nil, err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			resolved = full
			continue
		}
		target, err := os.Readlink(full)
		if err != nil {
			return "", nil, err
		}
		in.Links[full] = target
		if links++; links > 40 {
			return "", nil, nil
		}
		if filepath.IsAbs(target) {
			resolved = "/"
		}
		remaining = append(strings.Split(target, "/"), remaining...)
	}
	return resolved, info, nil
}

func (in *inputs) addFile(name string, info fs.FileInfo) error {
	if _, ok := in.Files[name]; ok {
		return nil
	}
	id := identify(info)
	file := input{Device: id.Device, Inode: id.Inode}
	// Reading one would appear as if the program has to run.
	if original, ok := in.placeholders[id]; ok {
		file.Placeholder = original
	} else if info.Sys().(*syscall.Stat_t).Nlink == 1 {
		copies, err := os.ReadDir(in.copies)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		file.Copy = strconv.Itoa(len(copies))
		if err := os.WriteFile(filepath.Join(in.copies, file.Copy), body, info.Mode().Perm()|0o600); err != nil {
			return err
		}
	}
	in.Files[name] = file
	return nil
}
