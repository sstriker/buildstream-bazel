package harvest

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/manifest"
)

// elfHeader returns the start of an ELF file for a class (1: 32-bit, 2: 64-bit)
// and a little-endian machine.
func elfHeader(class, machine byte) string {
	b := make([]byte, 64)
	copy(b, "\x7fELF")
	b[4], b[5], b[6], b[16], b[18] = class, 1, 1, 3, machine
	return string(b)
}

func arMember(name, body string) string {
	s := fmt.Sprintf("%-16s%-12d%-6d%-6d%-8s%-10d`\n%s", name, 0, 0, 0, "644", len(body), body)
	if len(body)%2 == 1 {
		s += "\n"
	}
	return s
}

var (
	elf64 = elfHeader(2, 62)
	elf32 = elfHeader(1, 3)
	elfX  = elfHeader(1, 62) // x32
	arm64 = elfHeader(2, 183)
)

const (
	cpu64 = "@platforms//cpu:x86_64"
	cpu32 = "@platforms//cpu:x86_32"
)

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	prefix := t.TempDir()
	for rel, body := range files {
		p := filepath.Join(prefix, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return prefix
}

func harvestExports(t *testing.T, prefix string) (map[string]*manifest.Export, []string) {
	t.Helper()
	im, warnings, err := Harvest(prefix, "sys", "prebuilts/sys")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*manifest.Export{}
	for _, ex := range im.Elements[0].Exports {
		out[ex.CMakeTarget] = ex
	}
	return out, warnings
}

func anchor(paths ...string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, manifest.PrefixAnchor+p)
	}
	return out
}

func pc(libdir, name string) string {
	return fmt.Sprintf("prefix=/usr\nlibdir=/usr/%s\nName: %s\nVersion: 1\nLibs: -L${libdir} -l%s\nCflags: -I${prefix}/include -I${libdir}/%s/include\n", libdir, name, name, name)
}

func TestHarvest_DescriptionsInEachLibraryDirectory(t *testing.T) {
	for _, dir := range []string{"lib", "lib64", "lib32", "lib/x86_64-linux-gnu"} {
		t.Run(dir, func(t *testing.T) {
			exports, _ := harvestExports(t, writeTree(t, map[string]string{
				dir + "/libfoo.so":        elf64,
				dir + "/pkgconfig/foo.pc": pc(dir, "foo"),
				dir + "/libbar.a":         "!<arch>\n" + arMember("bar.o/", elf64),
				dir + "/cmake/Bar/BarTargets.cmake": `add_library(Bar::bar STATIC IMPORTED)
set_target_properties(Bar::bar PROPERTIES IMPORTED_LOCATION_RELEASE "${_IMPORT_PREFIX}/` + dir + `/libbar.a")
`,
			}))
			foo, bar := exports["pkgconfig::foo"], exports["Bar::bar"]
			if foo == nil || bar == nil {
				t.Fatalf("missing exports: %v", exports)
			}
			if want := anchor(dir + "/libfoo.so"); !reflect.DeepEqual(foo.LinkPaths, want) {
				t.Errorf("foo link_paths = %v, want %v", foo.LinkPaths, want)
			}
			// libdir is an absolute path in this file, for where it got built.
			if want := []string{"include", dir + "/foo/include"}; !reflect.DeepEqual(foo.InterfaceIncludes, want) {
				t.Errorf("foo interface_includes = %v, want %v", foo.InterfaceIncludes, want)
			}
			if want := anchor(dir + "/libbar.a"); !reflect.DeepEqual(bar.LinkPaths, want) {
				t.Errorf("bar link_paths = %v, want %v", bar.LinkPaths, want)
			}
			// There is nothing to select for one platform.
			if foo.LinkPathPlatforms != nil || foo.IncludePlatforms != nil || bar.LinkPathPlatforms != nil {
				t.Errorf("unexpected platforms: %+v %+v", foo, bar)
			}
		})
	}
}

// TestHarvest_PlatformsOfLibraries: which of lib/ and lib64/ is for which CPU
// differs between systems, so only the files themselves can tell.
func TestHarvest_PlatformsOfLibraries(t *testing.T) {
	for _, tc := range []struct{ dir32, dir64 string }{
		{"lib", "lib64"},
		{"lib32", "lib"},
		{"lib/i386-linux-gnu", "lib/x86_64-linux-gnu"},
	} {
		t.Run(tc.dir32, func(t *testing.T) {
			exports, warnings := harvestExports(t, writeTree(t, map[string]string{
				tc.dir32 + "/libfoo.so":         elf32,
				tc.dir64 + "/libfoo.so":         elf64,
				tc.dir32 + "/pkgconfig/foo.pc":  pc(tc.dir32, "foo"),
				tc.dir64 + "/pkgconfig/foo.pc":  pc(tc.dir64, "foo"),
				tc.dir64 + "/libonly.so":        elf64,
				tc.dir64 + "/pkgconfig/only.pc": "Name: only\nLibs: -lonly\n",
			}))
			foo := exports["pkgconfig::foo"]
			if foo == nil {
				t.Fatalf("no foo in %v", exports)
			}
			want := map[string]string{
				manifest.PrefixAnchor + tc.dir32 + "/libfoo.so": cpu32,
				manifest.PrefixAnchor + tc.dir64 + "/libfoo.so": cpu64,
			}
			if !reflect.DeepEqual(foo.LinkPathPlatforms, want) {
				t.Errorf("link_path_platforms = %v, want %v", foo.LinkPathPlatforms, want)
			}
			want = map[string]string{tc.dir32 + "/foo/include": cpu32, tc.dir64 + "/foo/include": cpu64}
			if !reflect.DeepEqual(foo.IncludePlatforms, want) {
				t.Errorf("include_platforms = %v, want %v", foo.IncludePlatforms, want)
			}
			if only := exports["pkgconfig::only"]; only == nil || only.LinkPathPlatforms != nil {
				t.Errorf("only = %+v, want an export without platforms", only)
			}
			if len(warnings) != 0 {
				t.Errorf("unexpected warnings: %v", warnings)
			}
		})
	}
}

func TestHarvest_PlatformsOfBundles(t *testing.T) {
	bundle := func(dir string) string {
		return `add_library(Foo::foo STATIC IMPORTED)
set_target_properties(Foo::foo PROPERTIES IMPORTED_LOCATION_RELEASE "${_IMPORT_PREFIX}/` + dir + `/libfoo.a")
`
	}
	exports, _ := harvestExports(t, writeTree(t, map[string]string{
		"lib/libfoo.a":                     "!<arch>\n" + arMember("/", "abc") + arMember("foo.o/", elf32),
		"lib64/libfoo.a":                   "!<arch>\n" + arMember("#1/6", "foo.o\x00"+elf64),
		"lib/cmake/Foo/FooTargets.cmake":   bundle("lib"),
		"lib64/cmake/Foo/FooTargets.cmake": bundle("lib64"),
	}))
	want := map[string]string{
		manifest.PrefixAnchor + "lib/libfoo.a":   cpu32,
		manifest.PrefixAnchor + "lib64/libfoo.a": cpu64,
	}
	if got := exports["Foo::foo"].LinkPathPlatforms; !reflect.DeepEqual(got, want) {
		t.Errorf("link_path_platforms = %v, want %v", got, want)
	}
}

// TestHarvest_PlatformOfDirectory: a linker script doesn't tell what it's for,
// but the other libraries next to it do.
func TestHarvest_PlatformOfDirectory(t *testing.T) {
	exports, _ := harvestExports(t, writeTree(t, map[string]string{
		"lib/libz.so":            elf32,
		"lib64/libz.so":          elf64,
		"lib/libfoo.so":          "INPUT(-lz)\n",
		"lib64/libfoo.so":        "INPUT(-lz)\n",
		"share/pkgconfig/foo.pc": "Name: foo\nLibs: -lfoo\n",
	}))
	want := map[string]string{
		manifest.PrefixAnchor + "lib/libfoo.so":   cpu32,
		manifest.PrefixAnchor + "lib64/libfoo.so": cpu64,
	}
	if got := exports["pkgconfig::foo"].LinkPathPlatforms; !reflect.DeepEqual(got, want) {
		t.Errorf("link_path_platforms = %v, want %v", got, want)
	}
}

func TestHarvest_PlatformWithoutConstraint(t *testing.T) {
	exports, warnings := harvestExports(t, writeTree(t, map[string]string{
		"lib64/libfoo.so":        elf64,
		"libx32/libfoo.so":       elfX,
		"share/pkgconfig/foo.pc": "Name: foo\nLibs: -lfoo\n",
	}))
	foo := exports["pkgconfig::foo"]
	if want := anchor("lib64/libfoo.so"); !reflect.DeepEqual(foo.LinkPaths, want) {
		t.Errorf("link_paths = %v, want %v", foo.LinkPaths, want)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "libx32/libfoo.so") {
		t.Errorf("warnings = %v, want one about libx32/libfoo.so", warnings)
	}
}

// TestHarvest_SymlinkedLibraryDirectory: with lib64 as a symlink to lib, each
// file is there once.
func TestHarvest_SymlinkedLibraryDirectory(t *testing.T) {
	prefix := writeTree(t, map[string]string{"lib/libfoo.so": elf64, "lib/pkgconfig/foo.pc": pc("lib", "foo")})
	if err := os.Symlink("lib", filepath.Join(prefix, "lib64")); err != nil {
		t.Fatal(err)
	}
	h := &harvester{prefix: prefix, realPrefix: prefix}
	if got, want := h.configDirs("pkgconfig"), []string{filepath.Join(prefix, "lib/pkgconfig")}; !reflect.DeepEqual(got, want) {
		t.Errorf("configDirs = %v, want %v", got, want)
	}
}

// TestReadPlatform_StaysInTree: an absolute symlink refers to the system that
// the tree is for, not to the one that this runs on.
func TestReadPlatform_StaysInTree(t *testing.T) {
	outside := filepath.Join(writeTree(t, map[string]string{"libfoo.so": arm64}), "libfoo.so")
	prefix := writeTree(t, map[string]string{"lib/x86_64-linux-gnu/libz.so": elf64})
	if err := os.Symlink(outside, filepath.Join(prefix, "lib/x86_64-linux-gnu/libfoo.so")); err != nil {
		t.Fatal(err)
	}
	h := &harvester{prefix: prefix, realPrefix: prefix}
	if got := h.filePlatform("lib/x86_64-linux-gnu/libfoo.so"); got != cpu64 {
		t.Errorf("filePlatform = %q, want %q", got, cpu64)
	}
}

func TestTripletPlatform(t *testing.T) {
	for name, want := range map[string]string{
		"x86_64-linux-gnu":      cpu64,
		"i386-linux-gnu":        cpu32,
		"i686-pc-linux-gnu":     cpu32,
		"aarch64-linux-gnu":     "@platforms//cpu:aarch64",
		"arm-linux-gnueabihf":   "@platforms//cpu:armv7",
		"powerpc64le-linux-gnu": "@platforms//cpu:ppc64le",
		"x86_64-linux-gnux32":   noConstraint,
		"loongarch64-linux-gnu": noConstraint,
		"some-other-dir":        "",
		"glib-2.0":              "",
	} {
		if got := tripletPlatform(name); got != want {
			t.Errorf("tripletPlatform(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestHarvest_ToolchainLibrariesHaveNoOwner: in the prefix of a whole system the
// C library is there as well, but isn't part of the packages that link it.
func TestHarvest_ToolchainLibrariesHaveNoOwner(t *testing.T) {
	exports, warnings := harvestExports(t, writeTree(t, map[string]string{
		"lib64/libm.so":           elf64,
		"lib64/libdl.so":          elf64,
		"lib64/liba.so":           elf64,
		"lib64/pkgconfig/a.pc":    "Name: a\nLibs: -la -lm\n",
		"lib64/pkgconfig/py-1.pc": "Name: py-1\nLibs:\nLibs.private: -ldl\n",
		"lib64/pkgconfig/py-2.pc": "Name: py-2\nLibs:\nLibs.private: -ldl\n",
	}))
	for name, want := range map[string]*manifest.Export{
		"pkgconfig::a":    {LinkLibraries: []string{"a", "m"}, LinkPaths: anchor("lib64/liba.so")},
		"pkgconfig::py-1": {LinkLibraries: []string{"dl"}},
		"pkgconfig::py-2": {LinkLibraries: []string{"dl"}},
	} {
		got := exports[name]
		if got == nil {
			t.Errorf("%s is missing: %v", name, warnings)
			continue
		}
		if !reflect.DeepEqual(got.LinkLibraries, want.LinkLibraries) || !reflect.DeepEqual(got.LinkPaths, want.LinkPaths) || got.Deps != nil {
			t.Errorf("%s = %+v, want %+v", name, got, want)
		}
	}
}
