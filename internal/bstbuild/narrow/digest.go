package narrow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
)

// Digest returns what tells whether two trees are the same, including which files are
// executable.
func Digest(root string) (string, error) {
	hash := sha256.New()
	if err := artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		full := root + "/" + name
		if entry.IsDir() {
			_, err := fmt.Fprintf(hash, "%q directory\n", name)
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(full)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(hash, "%q link %q\n", name, target)
			return err
		}
		file, err := os.Open(full)
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(hash, "%q %t %d\n", name, info.Mode()&0o100 != 0, info.Size()); err != nil {
			return err
		}
		_, err = io.Copy(hash, file)
		return err
	}); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
