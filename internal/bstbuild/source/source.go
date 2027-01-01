// Package source puts the sources of BuildStream elements in place, from what
// got downloaded for them.
package source

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
)

// modificationTime is the one that all sources get, like BuildStream does.
// Otherwise make may attempt to regenerate files, such as configure scripts. It
// is the time that files on Bonanza's workers have by default, as workers don't
// store it: those that the kernel evicts from its cache get this time again.
var modificationTime = time.Unix(946684800, 0)

// Source is a source of an element, in the format of resolve.py. It has the
// fields that its kind needs.
type Source struct {
	Kind       string   `json:"kind"`
	Directory  string   `json:"directory"`
	URLs       []string `json:"urls"`
	BaseDir    *string  `json:"base_dir"`
	Exclude    []string `json:"exclude"`
	Filename   string   `json:"filename"`
	Executable bool     `json:"executable"`
	Commit     string   `json:"commit"`
	Path       string   `json:"path"`
	Strip      int      `json:"strip"`

	raw json.RawMessage
}

// UnmarshalJSON keeps the original, for programs that stage other kinds.
func (s *Source) UnmarshalJSON(data []byte) error {
	type plain Source
	s.raw = slices.Clone(data)
	return json.Unmarshal(data, (*plain)(s))
}

// Stager stages sources. Paths are absolute.
type Stager struct {
	// Sources has what got downloaded or is part of the project, by the index of
	// the source.
	Sources string
	// Programs are directories with programs named stage-<kind>, for kinds
	// that this package doesn't know. See RunProgram.
	Programs []string
	Tools    *sandbox.Proot
}

type stageFunction func(s *Stager, source *Source, download, destination string) error

var kinds = map[string]stageFunction{
	"anitya": func(_ *Stager, source *Source, download, destination string) error {
		return Unpack(download+"/file", destination, nil, source.Exclude)
	},
	"cpan":   stageDistribution,
	"docker": stageDocker,
	"git_module": func(s *Stager, source *Source, download, destination string) error {
		destination = filepath.Join(destination, source.Path)
		if err := os.MkdirAll(destination, 0o755); err != nil {
			return err
		}
		return s.Checkout(source.Commit, download, destination)
	},
	"git_repo": func(s *Stager, source *Source, download, destination string) error {
		return s.Checkout(source.Commit, download, destination)
	},
	"local":       stageLocal,
	"patch":       stagePatch,
	"patch_queue": stagePatchQueue,
	"pypi":        stageDistribution,
	"remote":      stageRemote,
	"tar": func(_ *Stager, source *Source, download, destination string) error {
		return Unpack(download+"/file", destination, source.BaseDir, nil)
	},
	"zip": func(_ *Stager, source *Source, download, destination string) error {
		return stageZip(source.BaseDir, download, destination)
	},
}

// Stage puts all sources in a directory.
func (s *Stager) Stage(sources []Source, root string) error {
	for i := range sources {
		destination := filepath.Join(root, sources[i].Directory)
		if err := os.MkdirAll(destination, 0o755); err != nil {
			return err
		}
		stage := kinds[sources[i].Kind]
		if stage == nil {
			stage = runProgram
		}
		if err := stage(s, &sources[i], fmt.Sprintf("%s/%d", s.Sources, i), destination); err != nil {
			return fmt.Errorf("source %d, of kind %s: %w", i, sources[i].Kind, err)
		}
	}
	return normalize(root)
}

// normalize makes permissions and times what BuildStream makes these.
func normalize(root string) error {
	p := files.NewParallel()
	return p.Wait(artifact.Walk(root, func(name string, entry fs.DirEntry) error {
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			return nil
		case entry.IsDir():
			// It can't be read without permission.
			return normalizeOne(root + "/" + name)
		}
		return p.Run(func() error { return normalizeOne(root + "/" + name) })
	}))
}

func normalizeOne(full string) error {
	info, err := os.Stat(full)
	if err != nil {
		return err
	}
	// BuildStream only stores whether files are executable.
	mode := fs.FileMode(0o644)
	if info.IsDir() || info.Mode()&0o100 != 0 {
		mode = 0o755
	}
	if info.Mode().Perm() != mode {
		if err := os.Chmod(full, mode); err != nil {
			return err
		}
	}
	return os.Chtimes(full, modificationTime, modificationTime)
}

// runProgram has another program stage a source:
//
//	stage-<kind> <source.json> <download> <destination> <rootfs> <temporary directory>
func runProgram(s *Stager, source *Source, download, destination string) error {
	name := "stage-" + strings.ReplaceAll(source.Kind, "_", "-")
	for _, directory := range s.Programs {
		program := directory + "/" + name
		if !artifact.IsFile(program) {
			continue
		}
		description := s.Tools.Temporary + "/source.json"
		if err := os.WriteFile(description, source.raw, 0o644); err != nil {
			return err
		}
		cmd := exec.Command(program, description, download, destination, s.Tools.Rootfs, s.Tools.Temporary)
		cmd.Stdout, cmd.Stderr = s.Tools.Output, s.Tools.Output
		return errors.Join(cmd.Run(), os.Remove(description))
	}
	return fmt.Errorf("there is no program %s", name)
}

// Program is what the main function of such a program has to call.
func Program(description any, stage func(s *Stager, download, destination string) error) {
	err := func() error {
		if len(os.Args) != 6 {
			return fmt.Errorf("usage: %s <source.json> <download> <destination> <rootfs> <temporary directory>", os.Args[0])
		}
		data, err := os.ReadFile(os.Args[1])
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, description); err != nil {
			return err
		}
		return stage(&Stager{Tools: &sandbox.Proot{
			Rootfs: os.Args[4], Temporary: os.Args[5], Output: os.Stderr,
		}}, os.Args[2], os.Args[3])
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (s *Stager) tool(directory, input string, command ...string) error {
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	return s.Tools.Tool(directory, []string{here, input}, command...)
}

// Checkout stages a commit, given the directory with the bare repository. Both
// the index and the repository are there, as builds may use git.
func (s *Stager) Checkout(commit, download, destination string) error {
	git := destination + "/.git"
	if err := copyTree(download+"/git", git); err != nil {
		return err
	}
	// Bonanza does not preserve empty directories.
	for _, name := range []string{"refs/heads", "refs/tags", "objects/info", "objects/pack"} {
		if err := os.MkdirAll(git+"/"+name, 0o755); err != nil {
			return err
		}
	}
	if err := s.tool(destination, download, "git", "config", "core.bare", "false"); err != nil {
		return err
	}
	return s.tool(destination, download, "git", "reset", "--quiet", "--hard", commit)
}

func stageDistribution(_ *Stager, source *Source, download, destination string) error {
	pattern := "*"
	if len(source.URLs) > 0 && strings.HasSuffix(source.URLs[0], ".zip") {
		return stageZip(&pattern, download, destination)
	}
	return Unpack(download+"/file", destination, &pattern, nil)
}

func stageZip(pattern *string, download, destination string) error {
	prefix := ""
	if pattern != nil && *pattern != "" {
		var err error
		if prefix, err = zipDirectory(download+"/file", *pattern); err != nil {
			return err
		}
	}
	return Unzip(download+"/file", destination, prefix, true)
}

func stageDocker(_ *Stager, _ *Source, download, destination string) error {
	data, err := os.ReadFile(download + "/image/manifest.json")
	if err != nil {
		return err
	}
	var manifest struct {
		Layers []any `json:"layers"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	if len(manifest.Layers) != 1 {
		return errors.New("images with multiple layers are not supported")
	}
	return Unpack(download+"/image/0", destination, new(string), nil)
}

func stageRemote(_ *Stager, source *Source, download, destination string) error {
	output := filepath.Join(destination, source.Filename)
	return copyFile(download+"/file", output, source.Executable)
}

func stageLocal(_ *Stager, source *Source, download, destination string) error {
	full := download + "/local"
	info, err := os.Stat(full)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return copyTree(full, destination)
	}
	return copyFile(full, filepath.Join(destination, path.Base(source.Path)), info.Mode()&0o100 != 0)
}

// apply runs a command for each patch, in order.
func (s *Stager) apply(download, destination string, command ...string) error {
	// It is a link to the file or directory in the project.
	full, err := filepath.EvalSymlinks(download + "/local")
	if err != nil {
		return err
	}
	patches := []string{full}
	if artifact.IsDirectory(full) {
		entries, err := os.ReadDir(full)
		if err != nil {
			return err
		}
		patches = nil
		for _, entry := range entries {
			patches = append(patches, full+"/"+entry.Name())
		}
	}
	for _, patch := range patches {
		if err := s.tool(destination, full, append(slices.Clone(command), patch)...); err != nil {
			return err
		}
	}
	return nil
}

func stagePatch(s *Stager, source *Source, download, destination string) error {
	return s.apply(download, destination, "patch", fmt.Sprintf("-p%d", source.Strip), "--batch", "-i")
}

func stagePatchQueue(s *Stager, _ *Source, download, destination string) error {
	return s.apply(download, destination, "git", "apply")
}

func copyFile(from, to string, executable bool) error {
	file, err := os.Open(from)
	if err != nil {
		return err
	}
	defer file.Close()
	return writeFile(to, file, executable)
}

// copyTree copies a directory, which may already exist.
func copyTree(from, to string) error {
	// The directory itself can be a symlink.
	from, err := filepath.EvalSymlinks(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		return err
	}
	p := files.NewParallel()
	return p.Wait(artifact.Walk(from, func(name string, entry fs.DirEntry) error {
		if entry.IsDir() {
			return os.MkdirAll(to+"/"+name, 0o755)
		}
		return p.Run(func() error {
			if entry.Type()&fs.ModeSymlink != 0 {
				target, err := os.Readlink(from + "/" + name)
				if err != nil {
					return err
				}
				return os.Symlink(target, to+"/"+name)
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			return copyFile(from+"/"+name, to+"/"+name, info.Mode()&0o100 != 0)
		})
	}))
}
