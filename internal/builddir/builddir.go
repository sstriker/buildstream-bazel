// Package builddir names the build directories that projects get converted in.
package builddir

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Make creates a temporary build directory for a project. Projects can
// have its path end up in what gets converted, for example by defining a macro
// for it. A conversion must have the same result each time, or everything that
// depends on it gets built again, so the name isn't random. That is only the
// case if the directory exists, as something else is converting the project.
func Make(prefix, sourceRoot string) (string, error) {
	hash := sha256.Sum256([]byte(sourceRoot))
	dir := filepath.Join(os.TempDir(), prefix+"-"+hex.EncodeToString(hash[:5]))
	if err := os.Mkdir(dir, 0o700); !errors.Is(err, fs.ErrExist) {
		return dir, err
	}
	return os.MkdirTemp("", prefix+"-*")
}
