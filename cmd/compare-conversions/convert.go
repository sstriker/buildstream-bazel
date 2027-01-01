package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/sstriker/buildstream-bazel/internal/buildfile"
	"github.com/sstriker/buildstream-bazel/internal/buildgraph"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// version is a version of the converter.
type version struct {
	name string
	// programs is the directory with convert-cmake-project and convert-element-cmake, and
	// digest the checksum of both.
	programs, digest string
}

// conversion is what a version of the converter makes of a project.
type conversion struct {
	// Failure has the end of the log if it can't convert the project.
	Failure string
	Graph   *buildgraph.Graph
	// Todos has what the converter reports that somebody needs to do.
	Todos map[string]bool
	// Digest is the checksum of all BUILD files.
	Digest string
}

// summaryVersion is to change if there is a change in what a conversion has.
const summaryVersion = "4"

// converterPrograms are the packages of the programs that make up a version.
var converterPrograms = []string{"./cmd/convert-cmake-project", "./converter/cmd/convert-element-cmake"}

// buildVersion compiles the programs from sources in a directory. Programs that an old version
// doesn't have are those of another one.
func buildVersion(name, source, programs string, other *version) (*version, error) {
	hash := sha256.New()
	for _, program := range converterPrograms {
		output := filepath.Join(programs, path.Base(program))
		if _, err := os.Stat(filepath.Join(source, program)); errors.Is(err, fs.ErrNotExist) && other != nil {
			if err := os.Link(filepath.Join(other.programs, path.Base(program)), output); err != nil {
				return nil, err
			}
		} else if err := goBuild(source, program, output); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(output)
		if err != nil {
			return nil, err
		}
		hash.Write(data)
	}
	return &version{name, programs, hex.EncodeToString(hash.Sum(nil))}, nil
}

// goBuild compiles a program such that equal code yields equal programs.
func goBuild(source, program, output string) error {
	command := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", output, program)
	command.Dir = source
	command.Env = append(os.Environ(), "CGO_ENABLED=0")
	if log, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("go build %s: %w\n%s", program, err, log)
	}
	return nil
}

// checkOut extracts a commit of the repository into a directory.
func checkOut(repository, commit, directory string) error {
	command := exec.Command("git", "archive", "--format=tar", commit)
	command.Dir = repository
	var output, log bytes.Buffer
	command.Stdout, command.Stderr = &output, &log
	if err := command.Run(); err != nil {
		return fmt.Errorf("git archive %s: %w\n%s", commit, err, &log)
	}
	reader := tar.NewReader(&output)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if header.Typeflag != tar.TypeReg {
			continue
		}
		name := filepath.Join(directory, filepath.FromSlash(header.Name))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		data, err := io.ReadAll(reader)
		if err != nil {
			return err
		}
		if err := os.WriteFile(name, data, header.FileInfo().Mode().Perm()); err != nil {
			return err
		}
	}
}

// converter converts projects of the corpus.
type converter struct {
	fetcher *fetcher
	corpus  *corpus
	// repository is the directory of this one, and cache one for results.
	repository, cache string
	// keep is where to write the BUILD files, if at all.
	keep string
	// environment is what else results depend on.
	environment string
}

// convert returns the conversion of a project, from the cache if possible.
func (c *converter) convert(v *version, p *project) (*conversion, error) {
	manifest := ""
	if p.ImportsManifest != "" {
		_, name, _ := strings.Cut(p.ImportsManifest, "//:")
		manifest = filepath.Join(c.repository, name)
	}
	key, err := c.key(v, p, manifest)
	if err != nil {
		return nil, err
	}
	cached := filepath.Join(c.cache, key+".gob")
	if c.keep == "" {
		if file, err := os.Open(cached); err == nil {
			defer file.Close()
			result := &conversion{}
			if gob.NewDecoder(file).Decode(result) == nil {
				return result, nil
			}
		}
	}
	result, err := c.run(v, p, manifest)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Name, err)
	}
	return result, writeCached(cached, result)
}

func writeCached(name string, result *conversion) error {
	file, err := os.CreateTemp(filepath.Dir(name), "result-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := errors.Join(gob.NewEncoder(file).Encode(result), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), name)
}

// key returns a checksum of everything that a conversion depends on.
func (c *converter) key(v *version, p *project, manifest string) (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	fmt.Fprintln(hash, summaryVersion, v.digest, c.environment, string(data))
	if manifest != "" {
		if data, err = os.ReadFile(manifest); err != nil {
			return "", err
		}
		hash.Write(data)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// run converts a project like bonanza/rules/cmake_project.bzl does.
func (c *converter) run(v *version, p *project, manifest string) (*conversion, error) {
	root, err := os.MkdirTemp("", "conversion-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(root)
	source := filepath.Join(root, "elements", p.Name)
	if err := c.fetcher.extract(p.URL, p.SHA256, p.StripPrefix, source); err != nil {
		return nil, err
	}
	for directory, archive := range p.ExtraArchives {
		if len(archive) != 3 {
			return nil, fmt.Errorf("extra_archives of %s: expected a URL, checksum and prefix", directory)
		}
		if err := c.fetcher.extract(archive[0], archive[1], archive[2], filepath.Join(root, directory)); err != nil {
			return nil, err
		}
	}
	for _, name := range p.Delete {
		if err := os.RemoveAll(filepath.Join(source, name)); err != nil {
			return nil, err
		}
	}
	if err := pyjson.WriteFile(filepath.Join(root, "options.json"), p.options()); err != nil {
		return nil, err
	}
	arguments := []string{"options.json"}
	if manifest != "" {
		arguments = append(arguments, manifest)
	}
	command := exec.Command(filepath.Join(v.programs, "convert-cmake-project"), arguments...)
	command.Dir = root
	command.Env = append(os.Environ(), "PATH="+v.programs+string(filepath.ListSeparator)+os.Getenv("PATH"))
	if log, err := command.CombinedOutput(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return nil, err
		}
		return &conversion{Failure: strings.ReplaceAll(string(tail(log)), root, "")}, nil
	}
	return c.summarize(v, p, root)
}

// buildDirectory matches the name of the directory that CMake configures in, in paths and in
// names made from these. Its suffix is made from the directory of the sources, which differs
// for each run.
var buildDirectory = regexp.MustCompile(`(convert[-_]element[-_]build[-_])[0-9a-f]{10}`)

// relativeRoot matches the directory of a conversion in paths that are relative to another.
var relativeRoot = regexp.MustCompile(`\.\./conversion-[0-9]+/`)

// normalize replaces what differs between two runs of the same converter in the BUILD files
// of a conversion.
func normalize(root string) error {
	return filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != buildfile.Name {
			return err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		normalized := relativeRoot.ReplaceAll(bytes.ReplaceAll(data, []byte(root), nil), []byte("../conversion-0/"))
		normalized = buildDirectory.ReplaceAll(normalized, []byte("${1}0000000000"))
		if bytes.Equal(data, normalized) {
			return nil
		}
		return os.WriteFile(full, normalized, 0o644)
	})
}

func (c *converter) summarize(v *version, p *project, root string) (*conversion, error) {
	if err := normalize(root); err != nil {
		return nil, err
	}
	result := &conversion{Todos: map[string]bool{}}
	var err error
	if result.Graph, err = buildgraph.Load(root); err != nil {
		return nil, err
	}
	var todos struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if data, err := os.ReadFile(filepath.Join(root, "conversion/todos.json")); err == nil {
		if err := json.Unmarshal(data, &todos); err != nil {
			return nil, err
		}
	}
	for _, todo := range todos.Todos {
		result.Todos[todo.ID] = true
	}
	hash := sha256.New()
	err = filepath.WalkDir(root, func(full string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != buildfile.Name {
			return err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		fmt.Fprintln(hash, name, len(data))
		hash.Write(data)
		if c.keep == "" {
			return nil
		}
		kept := filepath.Join(c.keep, v.name, p.Name, name)
		return errors.Join(os.MkdirAll(filepath.Dir(kept), 0o755), os.WriteFile(kept, data, 0o644))
	})
	result.Digest = hex.EncodeToString(hash.Sum(nil))
	return result, err
}
