package lower_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/cmakerun"
	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
	"github.com/sstriker/buildstream-bazel/converter/internal/lower"
)

// systemIncludeReply builds a one-target reply whose single PRIVATE
// include dir (priv) is flagged isSystem per the codemodel, plus a
// matching target_include_directories trace that scopes the dir
// PRIVATE so the converter routes it to compile-only copts. The trace
// dir is the absolute codemodel path so the privateIncludeDirs overlay
// matches inc.Path exactly.
func systemIncludeReply(t *testing.T, isSystem bool) (*fileapi.Reply, lower.Options, string) {
	t.Helper()
	src := t.TempDir()
	priv := filepath.Join(src, "priv")
	if err := os.MkdirAll(priv, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(priv, "p.h"), []byte("#pragma once\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.c"), []byte("#include \"p.h\"\nint f(){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &fileapi.Reply{
		Codemodel: fileapi.Codemodel{
			Paths: fileapi.CodemodelPaths{Source: src},
			Configurations: []fileapi.Configuration{{
				Name:    "Release",
				Targets: []fileapi.ConfigTargetRef{{Name: "foo", Id: "foo::@a"}},
			}},
		},
		Targets: map[string]fileapi.Target{
			"foo::@a": {
				Name:    "foo",
				Type:    "STATIC_LIBRARY",
				Sources: []fileapi.TargetSource{{Path: "a.c", CompileGroupIndex: 0}},
				CompileGroups: []fileapi.CompileGroup{{
					Language:      "C",
					SourceIndexes: []int{0},
					Includes:      []fileapi.CompileInclude{{Path: priv, IsSystem: isSystem}},
				}},
			},
		},
	}
	system := ""
	if isSystem {
		system = `"SYSTEM",`
	}
	trace := []byte(`{"args":["foo",` + system + `"PRIVATE",` + `"` + priv + `"],"cmd":"target_include_directories","file":"` + filepath.Join(src, "CMakeLists.txt") + `","line":3}` + "\n")
	return r, lower.Options{HostSourceRoot: src, TraceRaw: trace}, src
}

// TestSystemPrivateInclude_RoutesToIsystem pins the isSystem consumption:
// target_include_directories(foo SYSTEM PRIVATE priv) lands in compile-
// only copts as -isystem<dir> (not -I<dir>), so cmake's warning-
// suppressing SYSTEM flavour survives. PUBLIC system includes ride
// cc_library.includes, which Bazel already emits as -isystem.
func TestSystemPrivateInclude_RoutesToIsystem(t *testing.T) {
	r, opts, _ := systemIncludeReply(t, true)
	pkg, err := lower.ToIR(r, nil, opts)
	if err != nil {
		t.Fatalf("ToIR: %v", err)
	}
	got := pkg.Targets[0]
	if !containsStr(got.Copts, "-isystempriv") {
		t.Errorf("expected -isystempriv in copts; got %v", got.Copts)
	}
	if containsStr(got.Copts, "-Ipriv") {
		t.Errorf("SYSTEM private include should not emit -Ipriv; got %v", got.Copts)
	}
	if containsStr(got.Includes, "priv") {
		t.Errorf("PRIVATE include should not propagate via includes; got %v", got.Includes)
	}
}

// TestNonSystemPrivateInclude_RoutesToI pins the unchanged path: a plain
// PRIVATE include stays -I<dir>.
func TestNonSystemPrivateInclude_RoutesToI(t *testing.T) {
	r, opts, _ := systemIncludeReply(t, false)
	pkg, err := lower.ToIR(r, nil, opts)
	if err != nil {
		t.Fatalf("ToIR: %v", err)
	}
	got := pkg.Targets[0]
	if !containsStr(got.Copts, "-Ipriv") {
		t.Errorf("expected -Ipriv in copts; got %v", got.Copts)
	}
	if containsStr(got.Copts, "-isystempriv") {
		t.Errorf("non-system private include should not emit -isystem; got %v", got.Copts)
	}
}

// TestExportedDirectoryInclude_StaysPublic covers include_directories() of a
// directory that the target also exports without target_include_directories():
// brotli appends to INTERFACE_INCLUDE_DIRECTORIES with set_property(), which
// only the probe sees.
func TestExportedDirectoryInclude_StaysPublic(t *testing.T) {
	r, opts, src := systemIncludeReply(t, false)
	priv := filepath.Join(src, "priv")
	opts.TraceRaw = []byte(`{"args":["` + priv + `"],"cmd":"include_directories","file":"` + filepath.Join(src, "CMakeLists.txt") + `","line":3}` + "\n")
	for exported, want := range map[string]bool{"$<BUILD_INTERFACE:" + priv + ">": true, "": false} {
		opts.GenexProbes = []cmakerun.GenexProbe{{Name: "foo", Interface: map[string]string{"INCLUDE_DIRECTORIES": exported}}}
		pkg, err := lower.ToIR(r, nil, opts)
		if err != nil {
			t.Fatalf("ToIR: %v", err)
		}
		got := pkg.Targets[0]
		if containsStr(got.Includes, "priv") != want || containsStr(got.Copts, "-Ipriv") == want {
			t.Errorf("exported %q: includes = %v, copts = %v", exported, got.Includes, got.Copts)
		}
	}
}

// TestPrivateIncludes covers directories with generated headers, and ones next to CMake's
// top-level directory. These are in Includes, but PrivateIncludes has those that the target
// doesn't export: each linker of LLD has its own Options.inc.
func TestPrivateIncludes(t *testing.T) {
	r, opts, root := systemIncludeReply(t, false)
	build := t.TempDir()
	opts.TraceRaw = nil
	// Makes root the directory that labels are relative to.
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Codemodel.Paths = fileapi.CodemodelPaths{Source: filepath.Join(root, "llvm"), Build: build}
	foo := r.Targets["foo::@a"]
	foo.Sources[0].Path = filepath.Join(root, "a.c")
	foo.CompileGroups[0].Includes = nil
	var exported []string
	for _, dir := range []string{"lld/COFF", "lld/include"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{filepath.Join(root, dir), filepath.Join(build, "tools", dir)} {
			foo.CompileGroups[0].Includes = append(foo.CompileGroups[0].Includes, fileapi.CompileInclude{Path: path})
			if filepath.Base(dir) == "include" {
				exported = append(exported, path)
			}
		}
	}
	// Only one of the two directories with this label is exported, so that's public.
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	foo.CompileGroups[0].Includes = append(foo.CompileGroups[0].Includes,
		fileapi.CompileInclude{Path: filepath.Join(build, "src")}, fileapi.CompileInclude{Path: filepath.Join(root, "src")})
	exported = append(exported, filepath.Join(root, "src"))
	opts.GenexProbes = []cmakerun.GenexProbe{{Name: "foo", Interface: map[string]string{"INCLUDE_DIRECTORIES": strings.Join(exported, ";")}}}
	pkg, err := lower.ToIR(r, nil, opts)
	if err != nil {
		t.Fatalf("ToIR: %v", err)
	}
	got := pkg.Targets[0]
	if want := []string{"lld/COFF", "tools/lld/COFF", "lld/include", "tools/lld/include", "src"}; !slices.Equal(got.Includes, want) {
		t.Errorf("includes: got %q, want %q", got.Includes, want)
	}
	if want := []string{"lld/COFF", "tools/lld/COFF"}; !slices.Equal(got.PrivateIncludes, want) {
		t.Errorf("private includes: got %q, want %q", got.PrivateIncludes, want)
	}
	if want := []string{"tools/lld/COFF", "tools/lld/include", "src"}; !slices.Equal(got.BuildIncludes, want) {
		t.Errorf("build includes: got %q, want %q", got.BuildIncludes, want)
	}
}

// TestPrivateRootInclude_SetsRootInclude pins the abseil spinlock_wait/cctz fix:
// a PRIVATE target_include_directories at the ELEMENT ROOT (rel == "") must set
// RootInclude (→ include_prefix=<package dir> under split, so the target's own
// element-root-relative `#include "absl/..."` resolves) rather than fall into
// the private-include copt branch and emit a bogus bare `-I` (reanchor("")=="")
// while leaving RootInclude false.
func TestPrivateRootInclude_SetsRootInclude(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "h.h"), []byte("#pragma once\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.c"), []byte("#include \"h.h\"\nint f(){return 0;}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := &fileapi.Reply{
		Codemodel: fileapi.Codemodel{
			Paths: fileapi.CodemodelPaths{Source: src},
			Configurations: []fileapi.Configuration{{
				Name:    "Release",
				Targets: []fileapi.ConfigTargetRef{{Name: "foo", Id: "foo::@a"}},
			}},
		},
		Targets: map[string]fileapi.Target{
			"foo::@a": {
				Name:    "foo",
				Type:    "STATIC_LIBRARY",
				Sources: []fileapi.TargetSource{{Path: "a.c", CompileGroupIndex: 0}},
				CompileGroups: []fileapi.CompileGroup{{
					Language:      "C",
					SourceIndexes: []int{0},
					Includes:      []fileapi.CompileInclude{{Path: src}}, // the element root
				}},
			},
		},
	}
	// Scope the root include PRIVATE (abseil's spinlock_wait/cctz shape).
	trace := []byte(`{"args":["foo","PRIVATE","` + src + `"],"cmd":"target_include_directories","file":"` + filepath.Join(src, "CMakeLists.txt") + `","line":3}` + "\n")
	pkg, err := lower.ToIR(r, nil, lower.Options{HostSourceRoot: src, TraceRaw: trace})
	if err != nil {
		t.Fatalf("ToIR: %v", err)
	}
	got := pkg.Targets[0]
	if !got.RootInclude {
		t.Errorf("PRIVATE root include should set RootInclude=true; got false (copts=%v)", got.Copts)
	}
	if containsStr(got.Copts, "-I") {
		t.Errorf("PRIVATE root include must not emit a bogus bare -I copt; got %v", got.Copts)
	}
	if containsStr(got.Includes, "") {
		t.Errorf("root include must be dropped from includes (Bazel rejects [\"\"]); got %v", got.Includes)
	}
}

func containsStr(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
