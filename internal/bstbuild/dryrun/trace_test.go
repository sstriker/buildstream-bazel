package dryrun

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

func TestCheckCommand(t *testing.T) {
	const (
		nm      = `cwd:"build/x" execve("/usr/bin/x86-nm", ["x86-nm", "-pg", "a_s.o"], 0x1 /* 9 vars */) = 0`
		objcopy = `cwd:"build/x" execve("/usr/bin/objcopy", ["objcopy", "-O", "binary", "a.o", "a.bin"], 0x1) = 0`
	)
	for _, test := range []struct {
		line     string
		programs *introspect.Programs
		refused  bool
	}{
		{nm, nil, true},
		// The stand-in takes its place then.
		{nm, &introspect.Programs{}, false},
		{objcopy, &introspect.Programs{}, true},
		// It has a recipe do this.
		{strings.Replace(objcopy, "a.o", "changed.o", 1), &introspect.Programs{}, false},
	} {
		build := &bstbuild.Build{Element: &bstbuild.Element{BuildRoot: "/build"}, Stage: &artifact.Tree{Root: t.TempDir()}}
		d := &dryRun{Conversion: &introspect.Conversion{
			Observer: &bstbuild.Observer{Build: build},
			Options:  &introspect.Options{Programs: test.programs},
		}}
		d.Directory = t.TempDir()
		if err := errors.Join(os.Mkdir(d.Directory+"/state", 0o755), os.WriteFile(d.Directory+"/state/changed", []byte("/build/x/changed.o\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		var refused refusal
		if err := d.checkCommand([]byte(test.line), nil); errors.As(err, &refused) != test.refused {
			t.Errorf("%s: got %v", test.line, err)
		}
	}
}
