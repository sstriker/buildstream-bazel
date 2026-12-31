// Package assemble creates the artifact of an element from its interface, by replacing the
// placeholders of that.
//
// Without any that are left, the output isn't an interface. Debug information isn't there.
// It compresses files if their path has the suffix .gz, and nothing did so before.
package assemble

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

const debugDirectory = "usr/lib/debug"

func isDebug(name string) bool {
	return name == debugDirectory || strings.HasPrefix(name, debugDirectory+"/")
}

// Assemble creates the artifact, given the paths of files by where they get installed.
func Assemble(interfacePath string, built map[string]string, output string) error {
	a, err := artifact.Load(interfacePath)
	if err != nil {
		return err
	}
	if a.Interface == nil {
		return fmt.Errorf("%s is not an interface", interfacePath)
	}
	names, err := a.Files()
	if err != nil {
		return err
	}
	for _, name := range names {
		if isDebug(name) {
			continue
		}
		source, isBuilt := built[name]
		if !isBuilt {
			if a.Interface.Placeholders[name] != "" {
				return fmt.Errorf("nothing builds %s", name)
			}
			source = a.Path + "/files/" + name
		}
		if err := copyFile(source, a.Path+"/files/"+name, output+"/files/"+name); err != nil {
			return err
		}
	}
	directories := slices.DeleteFunc(append([]string(nil), a.Directories...), isDebug)
	links := map[string]string{}
	for name, target := range a.Links {
		if !isDebug(name) {
			links[name] = target
		}
	}
	return errors.Join(
		os.MkdirAll(output+"/files", 0o755),
		pyjson.WriteFile(output+"/tree.json", map[string]any{"directories": directories, "links": links}),
		files.CopyContents(a.Path+"/public.json", output+"/public.json"),
	)
}

// compress is like gzip --best --no-name.
func compress(data []byte) ([]byte, error) {
	var result bytes.Buffer
	writer, err := gzip.NewWriterLevel(&result, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	_, err = writer.Write(data)
	err = errors.Join(err, writer.Close())
	return result.Bytes(), err
}

// copyFile copies the contents of a file, and has it be executable if the one that it
// replaces is.
func copyFile(source, original, output string) error {
	if err := files.CopyContents(source, output); err != nil {
		return err
	}
	if strings.HasSuffix(output, ".gz") && source != original {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if !bytes.HasPrefix(data, []byte("\x1f\x8b")) {
			if data, err = compress(data); err != nil {
				return err
			}
			if err := os.WriteFile(output, data, 0o644); err != nil {
				return err
			}
		}
	}
	info, err := os.Stat(original)
	if err != nil {
		return err
	}
	return os.Chmod(output, 0o644|info.Mode()&0o111)
}
