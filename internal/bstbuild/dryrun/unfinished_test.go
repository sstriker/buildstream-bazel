package dryrun

import (
	"errors"
	"io"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

// newUnfinishedRun returns a dry run that has its sources.
func newUnfinishedRun(t *testing.T, programs introspect.Programs) *dryRun {
	t.Helper()
	element := &bstbuild.Element{BuildRoot: "/build", InstallRoot: "/install"}
	options := &introspect.Options{Programs: &programs}
	options.Element.Element = *element
	conversion, err := introspect.New(options, "", bstbuild.Paths{Stage: t.TempDir() + "/stage", Output: t.TempDir()}, nil, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(conversion.Temporary()) })
	d := &dryRun{Conversion: conversion, commands: []string{"configure", "make", "make install"}}
	if d.root, err = d.SourceRoot(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.c", "deleted.c", "sub/b.c"} {
		put(t, d.root+"/"+name, "source")
	}
	if err := os.MkdirAll(d.Directory+"/state", 0o755); err != nil {
		t.Fatal(err)
	}
	// What the file system has for a change that follows right away could be the same time.
	time.Sleep(20 * time.Millisecond)
	return d
}

func put(t *testing.T, name, contents string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(path.Dir(name), 0o755), os.WriteFile(name, []byte(contents), 0o644)); err != nil {
		t.Fatal(err)
	}
}

func TestContinue(t *testing.T) {
	archive := t.TempDir() + "/unfinished"
	first := newUnfinishedRun(t, introspect.Programs{Asks: true, Unfinished: archive})
	if err := first.watchProgress(); err != nil {
		t.Fatal(err)
	}
	if !artifact.Exists(first.Directory + "/stop") {
		t.Error("the stand-in won't stop commands")
	}
	modified := time.Unix(1700000000, 123456789)
	first.progress.failed = 1
	put(t, first.root+"/out/a.o", "object")
	put(t, first.root+"/sub/new", "new")
	put(t, first.root+"/libtool", "a"+libtoolLine+"b")
	put(t, first.root+"/../install/usr/x", "installed")
	put(t, first.Directory+"/state/recipes/r", "recipe")
	put(t, first.Directory+"/state/actual/r/object.o", "large")
	put(t, first.Directory+"/state/stopped", `{"cwd":"/build","argv":["sh","-c","xgcc"]}`+"\n")
	put(t, first.Temporary()+"/1.trace", "trace")
	put(t, first.Temporary()+"/other", "")
	if err := errors.Join(
		os.Chtimes(first.root+"/out/a.o", modified, modified),
		os.Chtimes(first.root+"/out", modified, modified),
		os.Chmod(first.root+"/out/a.o", 0o444),
		os.Symlink("a.o", first.root+"/out/link"),
		os.Chtimes(first.root+"/out", modified, modified),
		os.Remove(first.root+"/deleted.c"),
		first.writeUnfinished(nil),
	); err != nil {
		t.Fatal(err)
	}

	next := newUnfinishedRun(t, introspect.Programs{Continues: archive})
	if err := next.skipFinished(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(next.commands, ","); got != "make,make install" {
		t.Errorf("commands = %s", got)
	}
	// This one needed more sources.
	put(t, next.root+"/a.c", "contents")
	if err := next.restoreProgress(); err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string]string{
		next.root + "/a.c":                  "contents",
		next.root + "/out/a.o":              "object",
		next.root + "/sub/new":              "new",
		next.root + "/libtool":              "ab",
		next.root + "/../install/usr/x":     "installed",
		next.Directory + "/state/recipes/r": "recipe",
		next.Directory + "/earlier/1.trace": "trace",
	} {
		if data, err := os.ReadFile(name); err != nil || string(data) != expected {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
	}
	for _, name := range []string{next.root + "/deleted.c", next.Directory + "/state/actual", next.Directory + "/earlier/other"} {
		if artifact.Exists(name) {
			t.Errorf("%s exists", name)
		}
	}
	for _, name := range []string{"/out/a.o", "/out"} {
		if info, err := os.Stat(next.root + name); err != nil || !info.ModTime().Equal(modified) {
			t.Errorf("%s: %v, %v", name, info.ModTime(), err)
		}
	}
	if info, err := os.Stat(next.root + "/out/a.o"); err != nil || info.Mode() != 0o444 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if target, err := os.Readlink(next.root + "/out/link"); target != "a.o" {
		t.Errorf("target = %q, %v", target, err)
	}

	// Make has to run what got stopped again.
	if continued, err := next.checkContinued(); continued || err != nil || !artifact.Exists(next.Output+"/not_continued") {
		t.Errorf("continued = %v, %v", continued, err)
	}
	put(t, next.Temporary()+"/0.processes", `{"id":1,"cwd":"/build","argv":["sh","-c","xgcc"]}`+"\n")
	if continued, err := next.checkContinued(); !continued || err != nil {
		t.Errorf("continued = %v, %v", continued, err)
	}
}

// TestNotContinued has what another dry run can't continue after.
func TestNotContinued(t *testing.T) {
	for name, change := range map[string]func(d *dryRun) []string{
		"no failure": func(*dryRun) []string { return nil },
		"inspects":   func(*dryRun) []string { return []string{"recipe"} },
		"elsewhere":  func(d *dryRun) []string { put(t, d.Stage.Root+"/usr/lib/x", ""); return nil },
		"not Make":   func(d *dryRun) []string { put(t, d.Directory+"/state/not_stopped", "gcc\n"); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			archive := t.TempDir() + "/unfinished"
			d := newUnfinishedRun(t, introspect.Programs{Asks: true, Unfinished: archive})
			if err := d.watchProgress(); err != nil {
				t.Fatal(err)
			}
			if name != "no failure" {
				d.progress.failed = 0
			}
			if err := d.writeUnfinished(change(d)); err != nil {
				t.Fatal(err)
			}
			if file, err := os.Open(archive); err == nil {
				data, _ := io.ReadAll(file)
				t.Errorf("this wrote %d bytes", len(data))
			}
		})
	}
}
