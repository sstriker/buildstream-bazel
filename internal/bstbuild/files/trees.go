package files

import (
	"io/fs"
	"os"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/parallel"
)

// CopyTree copies a directory, which may already exist.
func CopyTree(from, to string) error {
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	p := parallel.New()
	return p.Wait(artifact.Walk(from, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return os.MkdirAll(to+"/"+name, 0o755)
		}
		return p.Run(func() error {
			if entry.Type()&fs.ModeSymlink == 0 {
				return Copy(from+"/"+name, to+"/"+name)
			}
			target, err := os.Readlink(from + "/" + name)
			if err != nil {
				return err
			}
			return os.Symlink(target, to+"/"+name)
		})
	}))
}

// SetTimes gives everything in a directory the modification time of sources.
func SetTimes(root string) error {
	p := parallel.New()
	return p.Wait(artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		return p.Run(func() error { return os.Chtimes(root+"/"+name, SourceTime, SourceTime) })
	}))
}
