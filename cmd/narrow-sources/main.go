// Command narrow-sources stages the sources of an element, without what conversions
// don't depend on.
//
//	narrow-sources [options] <options.json> <sources> <rootfs> <output>
//
// The output has the directory tree, and links.json with links to outside of it. If
// options.json has list_links, that has all links instead, for actions whose output can't
// have any. If it has keep_code, all code remains, and the file has_code exists.
//
// Git repositories go as well. Their paths are in repositories.json, as builds may look
// if there is one. Those that ask Git something get what the option git writes instead
// of the above: the file descriptions.json for git-stand-in if it is "description", or
// the actual repositories if it is "repository".
//
// For dry-run-element, the option list_code has this write the names of the files that
// are left without their code to narrowed.json. That can't tell what assembly code
// includes, so all of that remains. In return, this also leaves input of tools like
// Bison without its code, as compiler-stand-in takes the place of these. The same goes
// for data of tests and documentation, as dry-run-element notices if anything reads that.
// If those tools do run, which the option run_tools tells, their input remains. So does
// what the option needed has, as earlier conversions asked for that. The names of these are
// in kept.json.
//
// With the option digest, there also is a file of that name. It tells whether a description of
// the element, as update-descriptions stores, is of these sources.
//
// For configure-element, the option for_configure leaves out much more, as it takes few
// files to find out what the system supports. All others consist of a line with a marker
// and their own path, except for the ones that needed has.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/narrow"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/sandbox"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/source"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

type options struct {
	Element struct {
		BuildRoot string          `json:"build-root"`
		Sources   []source.Source `json:"sources"`
	} `json:"element"`
	Digest       bool   `json:"digest"`
	ForConfigure bool   `json:"for_configure"`
	Git          string `json:"git"`
	KeepCode     bool   `json:"keep_code"`
	// Needed has sources that remain as they are, see narrow.Patterns. With ForConfigure,
	// these are names.
	Needed    []string `json:"needed"`
	ListCode  bool     `json:"list_code"`
	RunTools  bool     `json:"run_tools"`
	ListLinks bool     `json:"list_links"`
}

func (o *options) purpose() narrow.Purpose {
	switch {
	case !o.ListCode:
		return narrow.ForConverter
	case o.RunTools:
		return narrow.ForCompilerStandIn
	}
	return narrow.ForStandIns
}

func main() {
	program.Main(func(log *os.File) error {
		var standIn string
		var programs []string
		flag.Func("git-stand-in", "the path of git-stand-in, to describe repositories", func(value string) (err error) {
			standIn, err = filepath.Abs(value)
			return err
		})
		flag.Func("source-programs", "a directory with programs for kinds of sources (repeatable)", func(value string) error {
			value, err := filepath.Abs(value)
			programs = append(programs, value)
			return err
		})
		flag.Parse()
		if flag.NArg() != 4 {
			return errors.New("usage: narrow-sources [options] <options.json> <sources> <rootfs> <output>")
		}
		var o options
		if err := pyjson.ReadFile(flag.Arg(0), &o); err != nil {
			return err
		}
		var paths [3]string
		for i := range paths {
			var err error
			if paths[i], err = filepath.Abs(flag.Arg(i + 1)); err != nil {
				return err
			}
		}
		sources, rootfs, output := paths[0], paths[1], paths[2]
		if err := os.MkdirAll(output, 0o755); err != nil {
			return err
		}
		temporary, err := os.MkdirTemp("", "narrow-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temporary)
		tools := &sandbox.Proot{Rootfs: rootfs, Temporary: temporary, Output: log}
		// The output gets moved from there, so it has to be in the same file system.
		staging, err := os.MkdirTemp(filepath.Dir(output), ".stage-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		root, err := stage(&o, staging, &source.Stager{Sources: sources, Programs: programs, Tools: tools})
		if err != nil {
			return err
		}
		if o.Git != "" {
			return writeGit(tools, o.Git, standIn, root, output)
		}
		return write(&o, root, output)
	})
}

// stage puts the sources in the directory that commands have these in.
func stage(o *options, staging string, stager *source.Stager) (string, error) {
	tree, err := artifact.NewTree(staging)
	if err != nil {
		return "", err
	}
	directory, err := tree.Directory(o.Element.BuildRoot)
	if err != nil {
		return "", err
	}
	root := tree.Root + "/" + directory
	return root, stager.Stage(o.Element.Sources, root)
}

func write(o *options, root, output string) error {
	repositories, err := narrow.Repositories(root)
	if err != nil {
		return err
	}
	if err := pyjson.WriteFile(output+"/repositories.json", repositories); err != nil {
		return err
	}
	for _, name := range repositories {
		if err := os.RemoveAll(root + "/" + name + "/.git"); err != nil {
			return err
		}
	}
	narrowed, kept := []string{}, []string{}
	if o.ForConfigure {
		kept, err = narrow.ForConfigure(root, o.Needed)
	} else if !o.KeepCode {
		narrowed, kept, err = narrow.Narrow(root, o.purpose(), o.Needed)
	}
	if err != nil {
		return err
	}
	if o.ListCode {
		err = pyjson.WriteFile(output+"/narrowed.json", narrowed)
	}
	if o.ListCode || o.ForConfigure {
		err = errors.Join(err, pyjson.WriteFile(output+"/kept.json", kept))
	}
	if err != nil {
		return err
	}
	if o.KeepCode {
		if err := os.WriteFile(output+"/has_code", nil, 0o644); err != nil {
			return err
		}
	}
	if o.Digest {
		digest, err := narrow.Digest(root)
		if err != nil {
			return err
		}
		if err := os.WriteFile(output+"/digest", []byte(digest), 0o644); err != nil {
			return err
		}
	}
	links, err := narrow.RemoveOutsideLinks(root, o.ListLinks)
	if err != nil {
		return err
	}
	if err := pyjson.WriteFile(output+"/links.json", links); err != nil {
		return err
	}
	return os.Rename(root, output+"/tree")
}

// writeGit writes what conversions that use Git get of its repositories.
func writeGit(tools *sandbox.Proot, kind, standIn, root, output string) error {
	if kind == "description" {
		// It can be a link to another repository, which isn't in the sandbox.
		standIn, err := filepath.EvalSymlinks(standIn)
		if err != nil {
			return err
		}
		return tools.Tool(root, []string{root, filepath.Dir(standIn), output}, standIn, "--describe", root, output+"/descriptions.json")
	}
	repositories, err := narrow.Repositories(root)
	if err != nil {
		return err
	}
	for _, name := range repositories {
		repository := root + "/" + name + "/.git"
		if artifact.IsFile(repository + "/index") {
			if err := narrow.IgnoreChanges(repository + "/index"); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		to := output + "/repositories/" + name + "/.git"
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if err := os.Rename(repository, to); err != nil {
			return err
		}
	}
	return nil
}
