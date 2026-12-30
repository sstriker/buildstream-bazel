package recognize

import (
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestIdentify(t *testing.T) {
	for _, test := range []struct{ output, family, version string }{
		{"Using built-in specs.\nTarget: x86_64-linux-gnu\ngcc version 13.3.0 (Ubuntu 13.3.0-6ubuntu2) \n", "gcc", "13.3.0"},
		{"Ubuntu clang version 18.1.3 (1ubuntu1)\nTarget: x86_64-pc-linux-gnu\nSelected GCC installation: /usr/lib/gcc/x86_64-linux-gnu/13\n", "clang", "18.1.3"},
		{"clang version 22.0.0git\n", "clang", "22.0.0git"},
		{"tcc version 0.9.27\n", "", ""},
	} {
		f, version := identify(test.output)
		name := ""
		if f != nil {
			name = f.name
		}
		if name != test.family || version != test.version {
			t.Errorf("identify(%q) = %q, %q", test.output, name, version)
		}
	}
}

func TestLanguage(t *testing.T) {
	for name, want := range map[string]string{
		"cc": "c", "gcc-13": "c", "x86_64-linux-gnu-gcc": "c", "clang-18": "c", "c++": "c++",
		"x86_64-unknown-linux-gnu-g++": "c++", "clang++-18": "c++",
		"gcc-ar": "", "clang-format": "", "ccache": "", "go": "", "cc1": "",
	} {
		if got := language(name); got != want {
			t.Errorf("language(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDrivers(t *testing.T) {
	trace := `cwd:"/b"  execve("/usr/bin/gcc", ["gcc", "--version"], 0x0) = 0
cwd:"/b"  execve("/usr/bin/cc", ["cc", "-o", "conftest", "conftest.c"], 0x0) = 0
cwd:"/b"  execve("/cross/bin/x86_64-linux-gnu-gcc", ["x86_64-linux-gnu-gcc", "-c", "a.c"], 0x0) = 0
cwd:"/b"  execve("/usr/bin/clang", ["clang", "a.o", "-target", "aarch64-linux-gnu", "--sysroot=/x \"y\"", "-o", "a"], 0x0) = 0
cwd:"/b"  execve("/usr/bin/install", ["install", "-c", "a", "/usr/bin/a"], 0x0) = 0`
	got, err := Drivers(strings.NewReader(trace))
	if err != nil {
		t.Fatal(err)
	}
	if want := []Compiler{
		{Path: "/cross/bin/x86_64-linux-gnu-gcc"},
		{Path: "/usr/bin/clang", Options: []string{`--sysroot=/x "y"`, "--target=aarch64-linux-gnu"}},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("Drivers() = %q, want %q", got, want)
	}
}

func compiler(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("there is no %s", name)
	}
	return path
}

func TestInspect(t *testing.T) {
	for family, name := range map[string]string{"gcc": "g++", "clang": "clang++"} {
		t.Run(family, func(t *testing.T) {
			toolchains, err := Inspect([]Compiler{{Path: compiler(t, name)}})
			if err != nil {
				t.Fatal(err)
			}
			if len(toolchains) != 1 || toolchains[0].Family != family {
				t.Fatalf("got %+v", toolchains)
			}
			tc := toolchains[0]
			if want := []string{"c", "c++"}; !slices.Equal(tc.Links, want) {
				t.Errorf("Links = %q, want %q", tc.Links, want)
			}
			if len(tc.IncludeDirectories["c"]) == 0 || tc.Programs["ld"] == "" || tc.Target == "" {
				t.Errorf("something is missing: %+v", tc)
			}
			for _, suffix := range []string{"/stdio.h", "/stdarg.h", "/vector", "/crti.o", "/libc.so.6"} {
				if !slices.ContainsFunc(tc.Files, func(f string) bool { return strings.HasSuffix(f, suffix) }) {
					t.Errorf("no file ends with %s", suffix)
				}
			}
			for _, file := range tc.Files {
				if strings.HasPrefix(file, os.TempDir()+"/recognize-toolchain") {
					t.Errorf("%s isn't part of the toolchain", file)
				}
			}
		})
	}
}

// Which names a build uses doesn't matter.
func TestInspectOtherNames(t *testing.T) {
	gcc := final(compiler(t, "gcc"))
	link := filepath.Join(t.TempDir(), "cc")
	if err := os.Symlink(gcc, link); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "c89")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexec "+gcc+" \"$@\"\n"), 0o777); err != nil {
		t.Fatal(err)
	}
	both, err := Inspect([]Compiler{{Path: script}, {Path: compiler(t, "gcc")}, {Path: link}})
	if err != nil {
		t.Fatal(err)
	}
	one, err := Inspect([]Compiler{{Path: compiler(t, "gcc")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(both) != 1 || both[0].Digest != one[0].Digest {
		t.Errorf("another name of a compiler made a difference")
	}
}

func TestInspectSeveral(t *testing.T) {
	toolchains, err := Inspect([]Compiler{{Path: compiler(t, "gcc")}, {Path: compiler(t, "clang")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(toolchains) != 2 || toolchains[0].Digest == toolchains[1].Digest {
		t.Errorf("got %d toolchains", len(toolchains))
	}
}

func toolchain(private, digest, provider string, others ...string) *Toolchain {
	providers := append([]string{provider}, others...)
	slices.Sort(providers)
	return &Toolchain{
		Family: "gcc", Version: "16", Target: "x86_64", Private: private, Digest: digest,
		Providers: providers, DriverProviders: []string{provider},
	}
}

// This has the structure of a compiler that builds itself twice, of which the second
// one is part of a filter.
func TestConverge(t *testing.T) {
	seed := toolchain("/usr/seed", "1", "seed.bst")
	first := toolchain("/cross", "2", "first.bst", "libc.bst")
	second := toolchain("/usr", "3", "second.bst", "libc.bst")
	last := toolchain("/usr", "3", "gcc.bst", "libc.bst")
	stages, err := Converge(map[string][]*Toolchain{
		"first.bst": {seed}, "libc.bst": {first},
		// Has programs that only run during the build.
		"second.bst": {seed, first},
		"base.bst":   {second},
		"a.bst":      {last}, "b.bst": {last},
	}, map[string][]string{"gcc.bst": {"base.bst"}})
	if err != nil {
		t.Fatal(err)
	}
	type summary struct {
		Name, SameAs    string
		Depth           int
		BuiltBy, UsedBy []string
	}
	var got []summary
	for _, s := range stages {
		got = append(got, summary{s.Name, s.SameAs, s.Depth, s.BuiltBy, s.UsedBy})
	}
	want := []summary{
		{"seed", "", 0, nil, []string{"first.bst", "second.bst"}},
		{"first", "", 1, []string{"seed"}, []string{"libc.bst", "second.bst"}},
		{"second", "", 2, []string{"first", "seed"}, []string{"base.bst"}},
		{"gcc", "second", 3, []string{"second"}, []string{"a.bst", "b.bst"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
}

func TestConvergeVaries(t *testing.T) {
	stages, err := Converge(map[string][]*Toolchain{
		"a.bst": {toolchain("/usr", "1", "gcc.bst")}, "b.bst": {toolchain("/usr", "2", "gcc.bst")},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) != 1 || !stages[0].Varies {
		t.Errorf("got %+v", stages)
	}
}

func TestConvergeCycle(t *testing.T) {
	if _, err := Converge(map[string][]*Toolchain{"gcc.bst": {toolchain("/usr", "1", "gcc.bst")}}, nil); err == nil {
		t.Error("a compiler can't build itself")
	}
}

func TestAttribute(t *testing.T) {
	tc := &Toolchain{
		Drivers: map[string]string{"c": "/x/gcc"}, Programs: map[string]string{"ld": "/x/ld"},
		Files:    []string{"/x/gcc", "/x/ld", "/x/libc.so.6", "/x/libz.so.1", "/x/other"},
		implicit: []string{"/x/libc.so.6", "/x/other"},
	}
	tc.Attribute(map[string]string{
		"/x/gcc": "gcc.bst", "/x/ld": "binutils.bst", "/x/libc.so.6": "glibc.bst", "/x/libz.so.1": "zlib.bst", "/x/gmp.h": "gmp.bst",
	})
	if want := []string{"binutils.bst", "gcc.bst", "glibc.bst", "zlib.bst"}; !slices.Equal(tc.Providers, want) {
		t.Errorf("Providers = %q", tc.Providers)
	}
	if !slices.Equal(tc.ProgramProviders, []string{"binutils.bst"}) || !slices.Equal(tc.ImplicitProviders, []string{"glibc.bst"}) {
		t.Errorf("got %+v", tc)
	}
	if !slices.Equal(tc.DriverProviders, []string{"gcc.bst"}) || !slices.Equal(tc.Unknown, []string{"/x/other"}) {
		t.Errorf("got %+v", tc)
	}
}

// The libraries of the target aren't the ones that the compiler itself uses.
func TestInspectCross(t *testing.T) {
	cross := compiler(t, "aarch64-linux-gnu-gcc")
	toolchains, err := Inspect([]Compiler{{Path: cross}, {Path: compiler(t, "gcc")}, {Path: compiler(t, "gcc"), Options: []string{"-m64"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(toolchains) != 2 {
		t.Fatalf("got %d toolchains", len(toolchains))
	}
	for _, tc := range toolchains {
		want := tc.ExecCPU
		if tc.Drivers["c"] == cross {
			want = "aarch64"
		}
		if tc.ExecCPU == "" || tc.TargetCPU != want {
			t.Errorf("%s runs on %q and compiles for %q", tc.Drivers["c"], tc.ExecCPU, tc.TargetCPU)
		}
	}
}

// Clang can compile for others by itself.
func TestInspectTarget(t *testing.T) {
	clang := compiler(t, "clang")
	toolchains, err := Inspect([]Compiler{{Path: clang, Options: []string{"--target=riscv64-linux-gnu"}}, {Path: clang}})
	if err != nil {
		t.Fatal(err)
	}
	if len(toolchains) != 2 || toolchains[0].TargetCPU == "riscv64" || toolchains[1].TargetCPU != "riscv64" {
		t.Errorf("got %+v", toolchains)
	}
}

// A compiler that has to build the C library first can't build programs, or find
// most headers.
func TestInspectWithoutLibrary(t *testing.T) {
	gcc := Compiler{compiler(t, "gcc"), []string{"--sysroot=" + t.TempDir()}}
	directory := t.TempDir()
	c, err := identifyDriver(gcc)
	if err != nil {
		t.Fatal(err)
	}
	i := newInspection(c, directory)
	// The one of another language.
	if err := os.WriteFile(filepath.Join(directory, "main.d"), []byte("main.o: "+gcc.Path+"\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := i.addUsed(Compiler{Path: "/nonexistent/gcc"}, "c"); err != nil {
		t.Fatal(err)
	}
	if len(i.files) != 0 || len(i.toolchain.Links) != 0 {
		t.Errorf("got files %v", i.files)
	}
}

func TestAddLinks(t *testing.T) {
	root := final(t.TempDir())
	if err := os.MkdirAll(root+"/usr/lib64", 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("usr/lib64", root+"/lib64"); err != nil {
		t.Fatal(err)
	}
	i := &inspection{files: map[string]bool{}}
	i.addLinks(root + "/lib64/ld-linux-x86-64.so.2")
	if want := map[string]bool{root + "/lib64": true}; !reflect.DeepEqual(i.files, want) {
		t.Errorf("got %v", i.files)
	}
}

func TestSearchPathSysroot(t *testing.T) {
	root := t.TempDir()
	for path, body := range map[string]string{
		"etc/ld.so.conf": "include ld.so.conf.d/*.conf\n", "etc/ld.so.conf.d/a.conf": "/opt/lib\n", "usr/lib/x86_64-linux-gnu/x": "",
	} {
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	got := searchPath(&elf.File{}, "/x", root)
	want := []string{"/opt/lib", "/lib64", "/lib", "/usr/lib64", "/usr/lib", "/usr/lib/x86_64-linux-gnu"}
	for i := range want {
		want[i] = root + want[i]
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
