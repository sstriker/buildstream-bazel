// Package artifact has what BuildStream elements install, in the format in
// which repository rules pass it to each other, and stages it. An artifact is
// a directory that contains:
//
//	files/         its regular files
//	tree.json      its directories and symlinks, which Bonanza would alter
//	public.json    what elements that depend on it need to know about it
package artifact

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
)

const maximumLinks = 40

// Tree is a root directory in which paths resolve like they do after chroot().
type Tree struct {
	Root string
	// mutex is for the others, as commands can run at the same time.
	mutex    sync.Mutex
	resolved map[string]string
	// links is how many symlinks are being followed.
	links int
}

// NewTree creates the directory if needed.
func NewTree(root string) (*Tree, error) {
	t := &Tree{Root: root}
	t.Forget()
	return t, os.MkdirAll(root, 0o755)
}

// Forget has to be called if something else may have replaced directories.
func (t *Tree) Forget() {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	t.resolved = map[string]string{"": ""}
}

func isLink(name string) bool {
	info, err := os.Lstat(name)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

// IsDirectory follows symlinks.
func IsDirectory(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.IsDir()
}

// IsFile follows symlinks.
func IsFile(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular()
}

// Exists doesn't follow symlinks.
func Exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

// Directory creates a directory, and returns its path without symlinks,
// relative to the root.
func (t *Tree) Directory(name string) (string, error) {
	t.mutex.Lock()
	defer t.mutex.Unlock()
	return t.directory(name)
}

func (t *Tree) directory(name string) (string, error) {
	name = strings.Trim(name, "/")
	if result, ok := t.resolved[name]; ok {
		return result, nil
	}
	parent, base := path.Split(name)
	directory, err := t.directory(parent)
	if err != nil {
		return "", err
	}
	result := strings.Trim(directory+"/"+base, "/")
	for isLink(t.Root + "/" + result) {
		if t.links == maximumLinks {
			return "", fmt.Errorf("too many levels of symbolic links: %s", name)
		}
		target, err := os.Readlink(t.Root + "/" + result)
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(target, "/") {
			target = result + "/../" + target
		}
		t.links++
		result, err = t.directory(path.Clean("/" + target))
		t.links--
		if err != nil {
			return "", err
		}
	}
	if err := makeDirectory(t.Root + "/" + result); err != nil {
		return "", err
	}
	t.resolved[name] = result
	return result, nil
}

// makeDirectory replaces anything else that is there.
func makeDirectory(full string) error {
	if IsDirectory(full) {
		return nil
	}
	if Exists(full) {
		if err := os.Remove(full); err != nil {
			return err
		}
	}
	return os.Mkdir(full, 0o755)
}

// Locate returns the actual path of something, of which it creates the
// directory.
func (t *Tree) Locate(name string) (string, error) {
	parent, base := path.Split(strings.Trim(name, "/"))
	directory, err := t.Directory(parent)
	return t.Root + "/" + directory + "/" + base, err
}

// Replace returns where to create a file or symlink. It is empty if there is
// a directory to keep.
func (t *Tree) Replace(name string) (string, error) {
	full, err := t.Locate(name)
	if err != nil {
		return "", err
	}
	if info, err := os.Lstat(full); err != nil {
		return full, nil
	} else if info.IsDir() {
		if entries, err := os.ReadDir(full); err != nil || len(entries) > 0 {
			return "", err
		}
	}
	t.Forget()
	return full, os.Remove(full)
}

// Follow returns the path of a file relative to the root, without symlinks. It
// creates nothing.
func Follow(root, name string) string {
	remaining := strings.Split(name, "/")
	var result []string
	for links := 0; len(remaining) > 0; {
		base := remaining[0]
		remaining = remaining[1:]
		switch base {
		case "", ".":
			continue
		case "..":
			result = result[:max(0, len(result)-1)]
			continue
		}
		full := root + "/" + strings.Join(append(result[:len(result):len(result)], base), "/")
		if links < maximumLinks {
			if target, err := os.Readlink(full); err == nil {
				links++
				if strings.HasPrefix(target, "/") {
					result = nil
				}
				remaining = append(strings.Split(target, "/"), remaining...)
				continue
			}
		}
		result = append(result, base)
	}
	return strings.Join(result, "/")
}

// Walk visits everything in a directory, with paths relative to that. It
// doesn't visit the directory itself.
func Walk(root string, visit func(name string, entry fs.DirEntry) error) error {
	return filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || full == root {
			return err
		}
		// The names in "." come without that.
		name, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		return visit(name, entry)
	})
}
