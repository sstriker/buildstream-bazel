package lower

import "testing"

// TestProjectToSourceRoot_TopLevelRelative pins the fix for the
// double-prefix bug surfaced by gtest + LLVM survey: cmake records
// installer paths as top-level-source-relative, not per-directory
// source-relative. Joining with dirSrc double-prefixes the path
// when the install() lives in a subdir CMakeLists.
func TestProjectToSourceRoot_TopLevelRelative(t *testing.T) {
	cases := []struct {
		name      string
		p         string
		labelRoot string
		cmakeSrc  string
		want      string
	}{
		{
			name:      "gtest dir installer — relative path is top-level",
			p:         "googletest/include",
			labelRoot: "/src",
			cmakeSrc:  "/src",
			want:      "googletest/include",
		},
		{
			name:      "fmt-shape — top-level CMakeLists path resolves the same",
			p:         "include/fmt/args.h",
			labelRoot: "/src",
			cmakeSrc:  "/src",
			want:      "include/fmt/args.h",
		},
		{
			name:      "LLVM tools subdir — path is top-level-relative not subdir",
			p:         "include/llvm-c/lto.h",
			labelRoot: "/src",
			cmakeSrc:  "/src",
			want:      "include/llvm-c/lto.h",
		},
		{
			name:      "absolute path inside cmakeSrc",
			p:         "/src/include/foo.h",
			labelRoot: "/src",
			cmakeSrc:  "/src",
			want:      "include/foo.h",
		},
		{
			name:      "path outside cmakeSrc returns empty",
			p:         "/elsewhere/foo.h",
			labelRoot: "/src",
			cmakeSrc:  "/src",
			want:      "",
		},
		{
			name:      "labels relative to the directory above",
			p:         "include/llvm-c/lto.h",
			labelRoot: "/src",
			cmakeSrc:  "/src/llvm",
			want:      "llvm/include/llvm-c/lto.h",
		},
		{
			name:      "directory next to cmakeSrc",
			p:         "/src/clang/include/clang-c/Index.h",
			labelRoot: "/src",
			cmakeSrc:  "/src/llvm",
			want:      "clang/include/clang-c/Index.h",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := projectToSourceRoot(tc.p, tc.labelRoot, tc.cmakeSrc)
			if got != tc.want {
				t.Errorf("projectToSourceRoot(p=%q, labelRoot=%q, cmakeSrc=%q) = %q; want %q",
					tc.p, tc.labelRoot, tc.cmakeSrc, got, tc.want)
			}
		})
	}
}

// TestProjectToBuildRoot pins the generated-install-entry fallback: an
// install(FILES) of a configure_file/genrule output records an absolute path
// under the cmake build dir (which projectToSourceRoot rejects), and
// projectToBuildRoot resolves it to the build-relative output name so it still
// packages. Source-relative paths, out-of-build paths, and missing build dirs
// return "".
func TestProjectToBuildRoot(t *testing.T) {
	const build = "/tmp/convert-build-123"
	cases := []struct {
		name, p, cmakeBuild, want string
	}{
		{"generated header under build", build + "/zconf.h", build, "zconf.h"},
		{"generated nested under build", build + "/include/cfg.h", build, "include/cfg.h"},
		{"dir element merely starting with .. is kept", build + "/..weird/cfg.h", build, "..weird/cfg.h"},
		{"relative path (source-relative) → empty", "include/zlib.h", build, ""},
		{"absolute outside build → empty", "/usr/include/x.h", build, ""},
		{"escapes build root → empty", build + "/../evil.h", build, ""},
		{"no build dir → empty", build + "/zconf.h", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := projectToBuildRoot(tc.p, tc.cmakeBuild); got != tc.want {
				t.Errorf("projectToBuildRoot(%q, %q) = %q; want %q", tc.p, tc.cmakeBuild, got, tc.want)
			}
		})
	}
}
