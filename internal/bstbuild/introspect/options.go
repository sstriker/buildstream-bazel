// Package introspect converts an element by asking its build system what it would build.
//
// This runs the commands of the element in the sandbox that the package bstbuild
// describes, but with a converter in place of the build system. That thereby gets the
// same arguments, environment and dependencies. Nothing gets compiled.
//
// The sources are those that narrow-sources stages. If they lack code that the project
// itself reads while it builds, this fails and needs to be given all of it. The output is
// a directory that contains:
//
//	build_files.json    contents of BUILD files, by their directory
//	report.json         "targets" that the build system would build, "exports" in the
//	                    format of an imports manifest, and the "headers" that get used:
//	                    names of the elements that these are from
//	changed/            files that BUILD files use, of which commands before the build
//	                    system created or changed the content
//	failure.json        why the element can't be converted, instead of the others
//	sandbox.json        the names of dependencies of which an interface suffices for
//	                    commands that generate code
//	interface/          what the element installs, if the converter can tell
//
// An interface is an artifact in which files that need to be built are empty:
//
//	placeholders.json   the kind of each of these files
//	generated.json      labels of those that targets of the conversion write
//	targets.json        labels of the targets that build the other ones, or of the source
//	                    that a file is a copy of, as far as the converter can tell
//	needed.json         libraries of the element that its shared libraries use
//	uses.json           names of elements with libraries that it links
//	complete            exists if the conversion has all else that is installed
//
// It can be passed in place of the artifact of a dependency. Then dependencies
// don't have to be built, nor does an edit of their code repeat conversions. Most
// of what build systems do is look for files, but projects may also run programs,
// or check that libraries have a function. If that involves a placeholder, the
// output is just needed.json, with the names of the elements to pass artifacts of. If
// that is about something that integration commands create, it has the program that does,
// to list in the option "integration".
//
// Labels refer to dependencies by names that all converted elements provide, so
// none of these need to be converted first: library_<name>, and installed_headers.
package introspect

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/program"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// Git tells how to take the place of git, which is why the sources lack repositories.
type Git struct {
	// StandIn is the program git-stand-in.
	StandIn string `json:"stand_in"`
	// Descriptions is what that needs to answer questions about a repository. If it is
	// empty and something asks one, needed.json has "git:description".
	Descriptions string `json:"descriptions"`
	// Repositories has the actual repositories, for questions that it has no answer to.
	// Then needed.json has "git:repository", and the element that has git.
	Repositories string `json:"repositories"`
	// Actual tells to use git itself.
	Actual bool `json:"actual"`
}

// Integration tells how to have placeholders of what integration commands create.
type Integration struct {
	// Tools is a directory with build-tracer and integration-replay.
	Tools string `json:"tools"`
	// Plan is the output of plan-integration.
	Plan string `json:"plan"`
	// Actual has "integration:" and the name of each program that has to run nevertheless.
	Actual []string `json:"actual"`
}

// Element has what only these conversions use of an element.
type Element struct {
	bstbuild.Element
	// Configure is how many of the commands configure it.
	Configure int `json:"configure"`
}

// Options are those that rules pass as a file.
type Options struct {
	Element     Element `json:"element"`
	PackagePath string  `json:"package_path"`
	// Repositories has those that targets can refer to, by the name of the element.
	Repositories map[string]string `json:"repositories"`
	// Targets has the paths of targets.json of elements that aren't there as an interface.
	Targets     map[string]string `json:"targets"`
	Git         Git               `json:"git"`
	Integration *Integration      `json:"integration"`

	// Kept is a directory with sources that an earlier attempt turned out to need.
	Kept string `json:"kept"`
	// Headers is the output of configure-headers, for configure-element.
	Headers string `json:"headers"`

	// The others are for dry-run-element.

	// Configured is the output of configure-element.
	Configured     string   `json:"configured"`
	Profile        bool     `json:"profile"`
	Repository     string   `json:"repository"`
	ToolchainCopts []string `json:"toolchain_copts"`
	// Tests has it find out which programs the tests of the project run. With Units, that is
	// for the tree that these run in.
	Tests bool `json:"tests"`
	// Units has it write how to compile and link each file, instead of BUILD files.
	Units       bool `json:"units"`
	WithoutLibc bool `json:"without_libc"`
	// Programs is for elements that run programs of their own that take long to compile.
	Programs *Programs `json:"programs"`
}

// Programs has those of an element that something else created. The first of several dry runs
// has none, and yields units for what the element links. Later ones get these.
type Programs struct {
	// Directory has each, by its identifier in units, in a directory for its kind.
	Directory string `json:"directory"`
	// Identifiers is a file with these, by kind and the ones in placeholders.
	Identifiers string `json:"identifiers"`
	// Asks is whether this only finds out which of these it takes, so isn't the last dry run.
	Asks bool `json:"asks"`
	// Unfinished is where to write what this did, if it asks for programs, and Continues what
	// another dry run wrote there. It then only does the rest.
	Unfinished string `json:"unfinished"`
	Continues  string `json:"continues"`
}

// Failure is why an element can't be converted.
type Failure struct {
	Tier    int
	Code    string
	Message string
}

func (f *Failure) Error() string {
	return f.Message
}

// WriteFailure writes the reason for which a conversion has no other result.
func (c *Conversion) WriteFailure(failure *Failure) error {
	return pyjson.WriteFile(c.Output+"/failure.json", map[string]any{
		"tier": failure.Tier, "code": failure.Code, "message": strings.ToValidUTF8(failure.Message, "?"),
	})
}

// isDueToWorker returns whether an error doesn't tell anything about the element.
func isDueToWorker(err error) bool {
	var number syscall.Errno
	if !errors.As(err, &number) {
		return false
	}
	switch number {
	case syscall.ENOENT, syscall.EEXIST, syscall.ENOTDIR, syscall.EISDIR:
		return false
	}
	return true
}

// Main is the main function of programs that convert elements. The function writes
// needed.json or a failure itself, if it knows of one.
func Main(execute func(c *Conversion) error) {
	program.Main(func(log *os.File) error {
		c, err := load(os.Args[1:], log)
		if err != nil {
			return err
		}
		defer os.RemoveAll(c.Temporary())
		defer os.RemoveAll(c.Stage.Root)
		err = execute(c)
		c.Log("Done")
		if err == nil || isDueToWorker(err) {
			return err
		}
		// A command that runs before the build system failed, or this program.
		// Dependents should not depend on that, so treat it like a refusal.
		fmt.Fprintln(log, err)
		if err := errors.Join(os.RemoveAll(c.Output), os.MkdirAll(c.Output, 0o755)); err != nil {
			return err
		}
		return c.WriteFailure(&Failure{2, "introspection-error", shorten(err.Error(), 1000)})
	})
}

// shorten leaves out the middle of long messages. Those can have a command, with why it
// failed before that.
func shorten(message string, size int) string {
	if len(message) <= size {
		return message
	}
	half := size / 2
	return strings.ToValidUTF8(message[:half]+"\n[...]\n"+message[len(message)-half:], "")
}

func load(arguments []string, log *os.File) (*Conversion, error) {
	if len(arguments) < 5 {
		return nil, fmt.Errorf("usage: %s <converter> <options.json> <sources> <rootfs> <output> [<name>=<artifact>...]", os.Args[0])
	}
	options := &Options{}
	if err := pyjson.ReadFile(arguments[1], options); err != nil {
		return nil, err
	}
	paths := []string{arguments[0], arguments[2], arguments[3], arguments[4]}
	for i, name := range paths {
		var err error
		if paths[i], err = filepath.Abs(name); err != nil {
			return nil, err
		}
	}
	artifacts, err := artifact.LoadAll(arguments[5:])
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(paths[3], 0o755); err != nil {
		return nil, err
	}
	// Commands like configure scripts run many processes and create many files. That takes
	// half as long as in the file system that workers give actions.
	stage, err := os.MkdirTemp("", "stage-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(stage, 0o755); err != nil {
		return nil, err
	}
	return New(options, paths[0], bstbuild.Paths{Sources: paths[1], Rootfs: paths[2], Output: paths[3], Stage: stage}, artifacts, log)
}
