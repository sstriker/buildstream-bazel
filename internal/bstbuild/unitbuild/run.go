package unitbuild

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"
	"sync"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/actionbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// outputs is where commands write to in the sandbox.
const outputs = "/tmp/units"

// box is the sandbox that commands run in.
type box struct {
	tree      *artifact.Tree
	rootfs    string
	temporary string
}

func newBox(s *actionbox.Sandbox, root, rootfs string) (*box, error) {
	tree, err := s.Stage(root)
	if err != nil {
		return nil, err
	}
	temporary, err := os.MkdirTemp("", "units-")
	if err != nil {
		return nil, err
	}
	return &box{tree, rootfs, temporary}, os.Mkdir(temporary+"/units", 0o755)
}

// remove deletes what commands wrote, which is a lot for elements like GCC.
func (b *box) remove() {
	_ = errors.Join(os.RemoveAll(b.temporary), os.RemoveAll(b.tree.Root))
}

// output returns the path of a file that a command wrote.
func (b *box) output(name string) string {
	return b.temporary + strings.TrimPrefix(outputs, "/tmp") + "/" + name
}

// overlay adds files, that replace those of elements.
func (b *box) overlay(directory string) error {
	return files.Visit(directory, func(name string, _ fs.DirEntry) error {
		return b.copy(directory+"/"+name, "/"+name)
	})
}

func (b *box) copy(from, name string) error {
	full, err := b.replace(name)
	if err != nil {
		return err
	}
	return files.CopyContents(from, full)
}

// replace returns the path of a file to write in place of what may be there. Files of the
// compiler driver are in the directory for temporary files.
func (b *box) replace(name string) (string, error) {
	if below, ok := strings.CutPrefix(name, "/tmp/"); ok {
		full := b.temporary + "/" + below
		if err := os.MkdirAll(path.Dir(full), 0o755); err != nil {
			return "", err
		}
		if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return full, nil
	}
	return b.tree.Replace(name)
}

func (b *box) directories(names []string) error {
	for _, name := range names {
		if _, err := b.tree.Directory(name); err != nil {
			return err
		}
	}
	return nil
}

// variables returns an environment as a map.
func variables(environment []string) map[string]string {
	result := map[string]string{}
	for _, v := range environment {
		name, value, _ := strings.Cut(v, "=")
		result[name] = value
	}
	return result
}

// run runs a command. What it writes is part of the error if it fails.
func (b *box) run(directory string, environment []string, arguments ...string) ([]byte, error) {
	var output bytes.Buffer
	err := actionbox.Run(b.tree, b.rootfs, b.temporary, sandbox.Command{
		Directory: directory, Arguments: arguments, Environment: variables(environment), Output: &output, Errors: &output,
	})
	if err != nil {
		return nil, fmt.Errorf("%w\n%s", err, output.Bytes())
	}
	return output.Bytes(), nil
}

// tool returns the path of a program of the toolchain that a compiler driver belongs to.
func (b *box) tool(driver string, environment []string, name string) (string, error) {
	output, err := b.run("/", environment, driver, "-print-prog-name="+name)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

// parallel calls a function for all names, for as many at a time as there are processors. It
// returns all errors.
func parallel(names []string, visit func(name string) error) error {
	limit := make(chan struct{}, runtime.NumCPU())
	failures := make([]error, len(names))
	var group sync.WaitGroup
	for i, name := range names {
		group.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			failures[i] = visit(name)
		})
	}
	group.Wait()
	return errors.Join(failures...)
}

func readDirectories(group string) (result []string, err error) {
	return result, pyjson.ReadFile(group+"/directories.json", &result)
}
