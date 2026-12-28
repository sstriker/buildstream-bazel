package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestWriteBundle(t *testing.T) {
	source, build, dir := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "bundle")
	for path, content := range map[string]string{
		source + "/a.h":        "header",
		source + "/data/x/y":   "data",
		build + "/a.pc":        "pkg-config",
		build + "/liba.so.1.2": "from an earlier build",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	intro := &Introspect{
		Targets: []Target{{
			Type:            "shared library",
			Filename:        []string{build + "/liba.so.1.2"},
			InstallFilename: []string{"/usr/lib/liba.so.1.2", "/usr/lib/liba.so.1", "/usr/lib/liba.so"},
		}, {
			Type:            "shared module",
			Filename:        []string{build + "/m/plugin.so"},
			InstallFilename: []string{"/usr/lib/a/plugin.so"},
			TargetSources:   []TargetSource{{Linker: []string{"cc"}, Parameters: []string{"-shared", "liba.so.1.2", "/usr/lib/libz.so"}}},
		}, {
			Type:            "executable",
			Filename:        []string{build + "/tool"},
			InstallFilename: []string{"/usr/bin/tool"},
		}, {
			Type:     "static library",
			Filename: []string{build + "/libinternal.a"},
		}},
		Installed: map[string]string{
			build + "/liba.so.1.2": "/usr/lib/liba.so.1.2",
			build + "/m/plugin.so": "/usr/lib/a/plugin.so",
			build + "/tool":        "/usr/bin/tool",
			build + "/generated.h": "/usr/include/generated.h",
			build + "/a.pc":        "/usr/lib/pkgconfig/a.pc",
			source + "/a.h":        "/usr/include/a.h",
			source + "/data":       "/usr/share/data",
			// Meson lists names of libraries like other links.
			"liba.so":   "/usr/lib/liba.so",
			"liba.so.1": "/usr/lib/liba.so.1",
			"alias":     "/usr/bin/alias",
		},
	}
	got, err := writeBundle(dir, intro, build)
	if err != nil {
		t.Fatal(err)
	}
	want := &Bundle{
		Placeholders: map[string]string{
			"usr/lib/liba.so.1.2":     "library",
			"usr/lib/a/plugin.so":     "library",
			"usr/bin/tool":            "program",
			"usr/include/generated.h": "file",
			"usr/bin/alias":           "link",
		},
		Needed:    map[string][]string{"usr/lib/a/plugin.so": {"usr/lib/liba.so.1.2"}},
		Generated: map[string]string{"usr/include/generated.h": "generated.h"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for path, content := range map[string]string{
		"usr/include/a.h":        "header",
		"usr/share/data/x/y":     "data",
		"usr/lib/pkgconfig/a.pc": "pkg-config",
		// Also through both links, and not what an earlier build left.
		"usr/lib/liba.so": "",
		"usr/bin/tool":    "",
	} {
		if got, err := os.ReadFile(filepath.Join(dir, path)); err != nil || string(got) != content {
			t.Errorf("%s has %q (%v), want %q", path, got, err, content)
		}
	}
}
