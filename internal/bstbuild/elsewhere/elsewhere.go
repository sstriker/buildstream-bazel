// Package elsewhere finds out whether commands change files of a sandbox other than those that
// these are supposed to.
package elsewhere

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
)

// Files are all those of a sandbox that commands shouldn't change.
type Files struct {
	root string
	// skipped are the directories where commands may do so.
	skipped map[string]bool
	// present has the names of files before the commands, by directory.
	present map[string]string
	started int64
}

// List remembers which files there are. It creates one with the given name to find out what
// the time is according to the file system. Directories are relative to the root.
func List(root, name string, skipped ...string) (*Files, error) {
	f := &Files{root: root, skipped: map[string]bool{}, present: map[string]string{}}
	for _, directory := range skipped {
		f.skipped[root+"/"+strings.Trim(directory, "/")] = true
	}
	if err := f.visit(root, func(directory string, entries []fs.DirEntry) error {
		f.present[directory] = namesOf(entries)
		return nil
	}); err != nil {
		return nil, err
	}
	var err error
	f.started, err = now(name)
	return f, err
}

func now(name string) (int64, error) {
	if err := os.WriteFile(name, nil, 0o644); err != nil {
		return 0, err
	}
	info, err := os.Stat(name)
	if err != nil {
		return 0, err
	}
	return info.ModTime().UnixNano(), nil
}

// Started returns when the commands did, in nanoseconds.
func (f *Files) Started() int64 {
	return f.started
}

// visit calls a function for each directory that isn't skipped, with what it has.
func (f *Files) visit(directory string, visit func(directory string, entries []fs.DirEntry) error) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	// Python stores what it compiled there.
	entries = slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == "__pycache__" })
	if err := visit(directory, entries); err != nil {
		return err
	}
	for _, entry := range entries {
		if full := directory + "/" + entry.Name(); entry.IsDir() && !f.skipped[full] {
			if err := f.visit(full, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func namesOf(entries []fs.DirEntry) string {
	var names strings.Builder
	for _, entry := range entries {
		names.WriteString(entry.Name() + "\n")
	}
	return names.String()
}

// Changed returns the path of something that commands changed, if they did. It doesn't matter if
// a file was there in the meantime, so this doesn't look at the times of directories.
func (f *Files) Changed() (string, error) {
	changed := ""
	err := f.visit(f.root, func(directory string, entries []fs.DirEntry) error {
		if names, ok := f.present[directory]; !ok || names != namesOf(entries) {
			changed = cmp.Or(strings.TrimPrefix(directory, f.root), "/")
			return fs.SkipAll
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			full := directory + "/" + entry.Name()
			info, err := os.Lstat(full)
			if err != nil {
				return err
			}
			if changeTime(info) > f.started {
				changed = strings.TrimPrefix(full, f.root)
				return fs.SkipAll
			}
		}
		return nil
	})
	if errors.Is(err, fs.SkipAll) {
		err = nil
	}
	return changed, err
}

// changeTime returns when something last changed a file, or its permissions.
func changeTime(info fs.FileInfo) int64 {
	changed := info.ModTime().UnixNano()
	// Other builds may add links to a file at the same time.
	if status, ok := info.Sys().(*syscall.Stat_t); ok && status.Nlink == 1 {
		changed = max(changed, status.Ctim.Nano())
	}
	return changed
}
