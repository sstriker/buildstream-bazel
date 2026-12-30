package bstbuild

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/pyjson"
)

// maximumOutput is how much of the output to provide. Bonanza fails if it
// exceeds a megabyte.
const maximumOutput = 512 << 10

const usage = `usage: %s [options] <element.json> <sources> <project> <rootfs> <output> [<name>=<path>...]

Paths are those of artifacts, or of interfaces as introspect.py describes. If the
element needs more than an interface of any, the output only has needed.json, with
the names of those to pass artifacts of.

`

// options has the paths and element that arguments refer to.
type options struct {
	paths       Paths
	element     Element
	artifacts   map[string]*artifact.Artifact
	integration *Integration
	found       string
}

// absolute makes paths absolute that aren't empty.
func absolute(names ...*string) error {
	for _, name := range names {
		if *name == "" {
			continue
		}
		var err error
		if *name, err = filepath.Abs(*name); err != nil {
			return err
		}
	}
	return nil
}

func parse(arguments []string) (*options, error) {
	o := &options{artifacts: map[string]*artifact.Artifact{}}
	flags := flag.NewFlagSet(arguments[0], flag.ExitOnError)
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), usage, arguments[0])
		flags.PrintDefaults()
	}
	flags.StringVar(&o.paths.Tracer, "tracer", "", "the path of build-tracer")
	flags.StringVar(&o.paths.Recording, "recording", "", "a directory to create, for what the commands do")
	flags.Func("source-programs", "a directory with programs for kinds of sources (repeatable)", func(value string) error {
		value, err := filepath.Abs(value)
		o.paths.SourcePrograms = append(o.paths.SourcePrograms, value)
		return err
	})
	var integration Integration
	flags.StringVar(&integration.Plan, "integration-plan", "", "the files that integration commands create, to write placeholders of these")
	flags.StringVar(&integration.Replay, "integration-replay", "", "the path of integration-replay, which does so")
	flags.Func("integration-actual", "integration:<name> of a program to run nevertheless (repeatable)", func(value string) error {
		integration.Actual = append(integration.Actual, value)
		return nil
	})
	interfaces := flags.String("interfaces", "", "a JSON file with paths of interfaces of artifacts, to find out which of these wouldn't suffice")
	flags.StringVar(&o.found, "found", "", "where to write the names of those")
	if err := flags.Parse(arguments[1:]); err != nil {
		return nil, err
	}
	if flags.NArg() < 5 {
		flags.Usage()
		return nil, errors.New("missing arguments")
	}
	o.paths.Sources, o.paths.Project, o.paths.Rootfs, o.paths.Output = flags.Arg(1), flags.Arg(2), flags.Arg(3), flags.Arg(4)
	if err := absolute(&o.paths.Tracer, &o.paths.Recording, &o.paths.Sources, &o.paths.Project, &o.paths.Rootfs, &o.paths.Output, &o.found); err != nil {
		return nil, err
	}
	if integration.Plan != "" {
		o.integration = &integration
	}
	if err := pyjson.ReadFile(flags.Arg(0), &o.element); err != nil {
		return nil, err
	}
	return o, o.load(flags.Args()[5:], *interfaces)
}

// load reads artifacts, and interfaces of these.
func (o *options) load(arguments []string, interfaces string) error {
	known := map[string]string{}
	if interfaces != "" {
		if err := pyjson.ReadFile(interfaces, &known); err != nil {
			return err
		}
	}
	for _, argument := range arguments {
		name, directory, ok := strings.Cut(argument, "=")
		if !ok {
			return fmt.Errorf("%s has no path", argument)
		}
		a, err := artifact.Load(directory)
		if err != nil {
			return err
		}
		if known[name] != "" {
			if a.Interface, err = artifact.LoadInterface(known[name]); err != nil {
				return err
			}
		}
		o.artifacts[name] = a
	}
	return nil
}

func (o *options) run(extra map[string]Kind, log io.Writer) error {
	for _, directory := range []string{o.paths.Output, o.paths.Recording} {
		if directory != "" {
			if err := os.MkdirAll(directory, 0o755); err != nil {
				return err
			}
		}
	}
	b, err := New(&o.element, o.paths, o.artifacts, log)
	if err != nil {
		return err
	}
	if o.integration != nil {
		b.UseIntegration(o.integration)
	}
	kind := extra[o.element.Type]
	if kind == nil {
		kind = kinds[o.element.Type]
	}
	if kind == nil {
		kind = func(*Build, string) (string, error) {
			return "", fmt.Errorf("elements of type %q are not supported", o.element.Type)
		}
	}
	needed, err := b.Execute(kind)
	if err != nil {
		return err
	}
	if len(needed) > 0 {
		return writeList(o.paths.Output+"/needed.json", needed)
	}
	if o.found != "" {
		return writeList(o.found, b.Found())
	}
	return nil
}

func writeList(name string, list []string) error {
	data, err := json.Marshal(append([]string{}, list...))
	if err != nil {
		return err
	}
	return os.WriteFile(name, data, 0o644)
}

// writeEnd copies the last part of a file.
func writeEnd(output io.Writer, file *os.File) error {
	size, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	omitted := max(0, size-maximumOutput)
	if omitted > 0 {
		fmt.Fprintf(output, "Omitted the first %d bytes of the output\n", omitted)
	}
	if _, err := file.Seek(omitted, io.SeekStart); err != nil {
		return err
	}
	_, err = io.Copy(output, file)
	return err
}

// findTemporary has temporary files be in the current directory if there is no
// other place for these.
func findTemporary() error {
	if file, err := os.CreateTemp("", "test-"); err == nil {
		return errors.Join(file.Close(), os.Remove(file.Name()))
	}
	here, err := os.Getwd()
	if err != nil {
		return err
	}
	return os.Setenv("TMPDIR", here)
}

// Main is the main function of programs that build elements. They only have the
// types of elements that they need, as changing a program repeats what it built.
func Main(extra map[string]Kind) {
	syscall.Umask(0o022)
	err := func() error {
		if err := findTemporary(); err != nil {
			return err
		}
		o, err := parse(os.Args)
		if err != nil {
			return err
		}
		log, err := os.CreateTemp("", "log-")
		if err != nil {
			return err
		}
		defer log.Close()
		if err := os.Remove(log.Name()); err != nil {
			return err
		}
		err = o.run(extra, log)
		return errors.Join(writeEnd(os.Stderr, log), err)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
