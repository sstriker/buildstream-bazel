package sandbox

import (
	"os"
	"path"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// root is a directory with what a rootfs has, and mount points for more. The rootfs can't be
// changed, as it is an input.
type root struct {
	rootfs, directory string
	// binds has what to mount, by path in the root.
	binds map[string]string
}

// place creates something to mount on.
func (r *root) place(source, name string) error {
	info, err := os.Stat(source)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return os.MkdirAll(r.directory+name, 0o755)
	}
	if err := os.MkdirAll(path.Dir(r.directory+name), 0o755); err != nil {
		return err
	}
	return os.WriteFile(r.directory+name, nil, 0o644)
}

// fill adds what a directory of the rootfs has. Those that have a mount point below them are
// created, others get mounted.
func (r *root) fill(directory string, targets []string) error {
	entries, err := os.ReadDir(r.rootfs + directory)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := path.Join(directory, entry.Name())
		if _, ok := r.binds[name]; ok {
			continue
		}
		hasTarget := false
		for _, target := range targets {
			hasTarget = hasTarget || strings.HasPrefix(target, name+"/")
		}
		switch {
		case entry.Type()&os.ModeSymlink != 0:
			target, err := os.Readlink(r.rootfs + name)
			if err != nil {
				return err
			}
			if err := os.Symlink(target, r.directory+name); err != nil {
				return err
			}
		case entry.IsDir() && hasTarget:
			if err := os.Mkdir(r.directory+name, 0o755); err != nil {
				return err
			}
			if err := r.fill(name, targets); err != nil {
				return err
			}
		default:
			r.binds[name] = r.rootfs + name
			if err := r.place(r.rootfs+name, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// newRoot creates one in an empty directory. Binds are like those of a Command.
func newRoot(rootfs, directory, temporary string, binds map[string]string) (*root, error) {
	r := &root{rootfs, directory, map[string]string{"/proc": "/proc", "/dev": "/dev", "/tmp": temporary}}
	for source, target := range binds {
		r.binds[path.Clean(target)] = path.Clean(source)
	}
	targets := artifact.SortedKeys(r.binds)
	if err := r.fill("/", targets); err != nil {
		return nil, err
	}
	for _, target := range targets {
		if err := r.place(r.binds[target], target); err != nil {
			return nil, err
		}
		// What is mounted at /tmp hides the above.
		if below, ok := strings.CutPrefix(target, "/tmp"); ok && below != "" {
			if err := (&root{directory: temporary}).place(r.binds[target], below); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}

// RunInRootfs runs a command with a directory as its root that can't be changed, such as an
// input. Binds can be anywhere. Programs are found in $PATH.
func RunInRootfs(rootfs, temporary string, c Command) error {
	directory, err := os.MkdirTemp("", "rootfs-")
	if err != nil {
		return err
	}
	// Nothing is mounted here, as far as this process can see.
	defer os.RemoveAll(directory)
	r, err := newRoot(rootfs, directory, temporary, c.Binds)
	if err != nil {
		return err
	}
	c.Root, c.Binds = directory, map[string]string{}
	for target, source := range r.binds {
		c.Binds[source] = target
	}
	c.Arguments = append([]string{"/usr/bin/env"}, c.Arguments...)
	return Run(c)
}
