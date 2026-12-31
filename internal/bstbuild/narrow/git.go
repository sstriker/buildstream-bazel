package narrow

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/patterns"
)

var (
	// Files that may run Git, and what tells that they do. URLs don't.
	mayUseGit = patterns.Full(`meson_options\.txt|.*\.(?:sh|pl|in)|` + buildNames)
	git       = regexp.MustCompile(`(?i)(?:\A|[^a-z0-9@.])git(?:\z|[^a-z0-9@.:/])|vcs_tag|(?:\A|[^\w-])\.git\b`)
)

// UsesGit returns whether what a project builds is likely to depend on its Git repository.
func UsesGit(root string) (bool, error) {
	// Python's build backends may do so without being told to.
	for _, name := range []string{"pyproject.toml", "setup.py"} {
		if _, err := os.Stat(root + "/" + name); err == nil {
			return true, nil
		}
	}
	result := false
	return result, artifact.Walk(root, func(file string, entry fs.DirEntry) error {
		full := root + "/" + file
		if entry.IsDir() {
			if entry.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !artifact.IsFile(full) || !mayUseGit.MatchString(entry.Name()) && !IsExecutable(full) {
			return nil
		}
		contents, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if git.Match(contents) {
			result = true
			return filepath.SkipAll
		}
		return nil
	})
}

// Repositories returns the paths of directories with a Git repository.
func Repositories(root string) ([]string, error) {
	result := []string{}
	err := artifact.Walk(root, func(file string, entry fs.DirEntry) error {
		if entry.Name() != ".git" || !artifact.IsDirectory(root+"/"+file) {
			return nil
		}
		result = append(result, path.Dir(file))
		if entry.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	slices.Sort(result)
	return result, err
}

// IgnoreChanges has Git assume that files are unchanged, as projects can put that in their
// version. This also removes what differs each time that Git creates the files.
func IgnoreChanges(index string) error {
	contents, err := os.ReadFile(index)
	if err != nil {
		return err
	}
	const header = 12
	if len(contents) < header+sha1.Size || !bytes.HasPrefix(contents, []byte("DIRC")) {
		return nil
	}
	if version := binary.BigEndian.Uint32(contents[4:]); version != 2 && version != 3 {
		return nil
	}
	offset := header
	for range binary.BigEndian.Uint32(contents[8:]) {
		// Times, device and inode; owner and size. The mode is in between.
		clear(contents[offset : offset+24])
		clear(contents[offset+28 : offset+40])
		flags := offset + 60
		contents[flags] |= 0x80
		names := flags + 2
		if contents[flags]&0x40 != 0 {
			names += 2
		}
		end := names + bytes.IndexByte(contents[names:], 0)
		// Entries end with one up to eight zeros, for alignment.
		offset += (end-offset)/8*8 + 8
	}
	// A checksum of zeros isn't verified, but not all versions support that.
	body := len(contents) - sha1.Size
	checksum := sha1.Sum(contents[:body])
	copy(contents[body:], checksum[:])
	if err := os.Remove(index); err != nil {
		return err
	}
	return os.WriteFile(index, contents, 0o644)
}
