// Package placeholder writes files in place of what programs would create.
//
// Its first line starts with a marker, for build-tracer to tell which commands
// read it. That is followed by "integration:" and the name of the program,
// which then has to run after all. The second line has the path, in case
// another command moves the file.
package placeholder

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const actualSuffix = ".actual"

// Exec runs the program that this one is in place of, which has been renamed
// to have the extension .actual.
func Exec() error {
	path, err := exec.LookPath(os.Args[0])
	if err != nil {
		return err
	}
	return syscall.Exec(path+actualSuffix, os.Args, os.Environ())
}

// Create creates files and directories in place of a program. The file marker
// in the given directory has the marker.
func Create(directory, tool string, files, directories []string) error {
	marker, err := os.ReadFile(filepath.Join(directory, "marker"))
	if err != nil {
		return err
	}
	for _, path := range directories {
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	for _, path := range files {
		if err := write(path, fmt.Sprintf("%sintegration:%s\n%s\n", strings.TrimSuffix(string(marker), "\n"), tool, path)); err != nil {
			return err
		}
	}
	return nil
}

func write(path, body string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// The file could be a link to that of an artifact.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.WriteFile(path, []byte(body), 0o644)
}

// Log adds a line of JSON to a file.
func Log(path string, value any) error {
	line, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(append(line, '\n'))
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
