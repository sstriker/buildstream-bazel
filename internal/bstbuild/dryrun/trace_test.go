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
		readelf = `cwd:"build/x" execve("/usr/bin/readelf", ["readelf", "-d", "liba.so"], 0x1) = 0`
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
		// This only is for a warning.
		{readelf, nil, false},
		{strings.Replace(readelf, "-d", "-a", 1), nil, true},
		{strings.Replace(readelf, "liba.so", "libb.so", 1), nil, true},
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
		const check = `cwd:"build/x" execve("/bin/sh", ["/bin/sh", "-c", "if readelf -d liba.so | grep -F -q TEXTREL; then echo \"WARNING: TEXTREL found in 'liba.so'\"; fi"], 0x1) = 0`
		allowed := &inconsequential{checked: map[string]bool{}}
		allowed.add([]byte(check))
		var refused refusal
		if err := d.checkCommand([]byte(test.line), allowed); errors.As(err, &refused) != test.refused {
			t.Errorf("%s: got %v", test.line, err)
		}
	}
}

func TestExplain(t *testing.T) {
	failure := errors.New("make failed")
	for _, test := range []struct {
		checked  error
		expected string
	}{
		{nil, "make failed"},
		{refusal("nm uses a.o"), "make failed\nThis can be because nm uses a.o"},
		{errors.New("no trace"), "make failed\nno trace"},
	} {
		if err := explain(failure, test.checked); !errors.Is(err, failure) || err.Error() != test.expected {
			t.Errorf("got %q instead of %q", err, test.expected)
		}
	}
}
