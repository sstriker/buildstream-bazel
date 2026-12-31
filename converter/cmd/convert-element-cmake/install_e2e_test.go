package main

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/cli"
)

const installProject = `cmake_minimum_required(VERSION 3.20)
project(p VERSION 1.2 LANGUAGES C)
add_library(base SHARED base.c)
add_library(p SHARED p.c gen.h)
target_include_directories(p PRIVATE ${CMAKE_BINARY_DIR})
target_link_libraries(p PRIVATE base)
set_target_properties(p PROPERTIES VERSION 1.2 SOVERSION 1)
add_executable(tool tool.c)
target_link_libraries(tool p)
add_subdirectory(sub)
configure_file(conf.h.in conf.h)
add_custom_command(OUTPUT gen.h COMMAND ${CMAKE_COMMAND} -E copy ${CMAKE_SOURCE_DIR}/p.h gen.h)
install(TARGETS base p tool EXPORT p RUNTIME DESTINATION bin LIBRARY DESTINATION lib)
install(EXPORT p DESTINATION lib/cmake/p FILE pConfig.cmake)
install(FILES p.h ${CMAKE_BINARY_DIR}/conf.h ${CMAKE_BINARY_DIR}/gen.h DESTINATION include)
install(FILES ${CMAKE_BINARY_DIR}/gen.h DESTINATION include RENAME renamed.h)
`

// TestE2E_OutInstallDir has a project installed without building it, and
// compares the result to an actual installation.
func TestE2E_OutInstallDir(t *testing.T) {
	for _, tool := range []string{"cmake", "ninja", "cc"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH: %v", tool, err)
		}
	}
	source, tmp := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{
		"CMakeLists.txt": installProject,
		"base.c":         "int base(void) { return 0; }\n",
		"p.c":            "#include \"gen.h\"\nint base(void);\nint p(void) { return base(); }\n",
		"p.h":            "int p(void);\n",
		"tool.c":         "int p(void);\nint main() { return p(); }\n",
		"sub/check.c":    "int main() { return 0; }\n",

		"sub/CMakeLists.txt": "add_executable(check check.c)\n",
		"conf.h.in":          "#define V \"@PROJECT_VERSION@\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(source, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(source, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	build, real := filepath.Join(tmp, "build"), filepath.Join(tmp, "real")
	for _, args := range [][]string{
		{"-S", source, "-B", build, "-G", "Ninja", "-DCMAKE_INSTALL_PREFIX=/usr", "-DCMAKE_BUILD_TYPE=Release"},
		{"--build", build},
		{"--install", build},
	} {
		cmd := exec.Command("cmake", args...)
		cmd.Env = append(os.Environ(), "DESTDIR="+real)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("cmake %v: %v\n%s", args, err, output)
		}
	}

	dir, reportPath := filepath.Join(tmp, "install"), filepath.Join(tmp, "report.json")
	args, status := cli.Parse([]string{
		"--source-root", source, "--allow-cmake-version-mismatch", "--out-build", filepath.Join(tmp, "BUILD.bazel"),
		"--out-install-dir", dir, "--out-install-report", reportPath,
		"--split-packages", "--out-not-installed", filepath.Join(tmp, "not_installed.json"), "--cmake-define", "CMAKE_INSTALL_PREFIX=/usr",
	}, os.Stderr)
	if status != cli.ExitSuccess {
		t.Fatalf("Parse returned %d", status)
	}
	if err := run(args); err != nil {
		t.Fatal(err)
	}

	if got := string(readFile(t, filepath.Join(tmp, "not_installed.json"))); got != `["//sub:check"]` {
		t.Errorf("not installed: %s", got)
	}
	want, got := installedFiles(t, real), installedFiles(t, dir)
	if !maps.Equal(want, got) {
		t.Errorf("installed %v, want %v", got, want)
	}
	body, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	var report installReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatal(err)
	}
	placeholders := map[string]string{
		"usr/bin/tool": "program", "usr/lib/libbase.so": "library", "usr/lib/libp.so.1.2": "library",
		"usr/include/gen.h": "file", "usr/include/renamed.h": "file",
	}
	if !maps.Equal(report.Placeholders, placeholders) {
		t.Errorf("placeholders are %v", report.Placeholders)
	}
	if needed := report.Needed["usr/lib/libp.so.1.2"]; len(needed) != 1 || needed[0] != "usr/lib/libbase.so" {
		t.Errorf("libp needs %v", needed)
	}
	if !maps.Equal(report.Generated, map[string]string{"usr/include/gen.h": "gen.h", "usr/include/renamed.h": "gen.h"}) {
		t.Errorf("generated files are %v", report.Generated)
	}
	for path := range got {
		same := string(readFile(t, filepath.Join(real, path))) == string(readFile(t, filepath.Join(dir, path)))
		target, err := filepath.EvalSymlinks(filepath.Join(dir, path))
		if err != nil {
			t.Fatal(err)
		}
		if kind := placeholders[relativeTo(dir, target)]; same != (kind == "") {
			t.Errorf("%s is the same as when it is built: %v, but its kind is %q", path, same, kind)
		}
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// installedFiles returns the mode of each file, or what it links to.
func installedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files[relativeTo(dir, path)] = info.Mode().String()
		if info.Mode()&fs.ModeSymlink != 0 {
			files[relativeTo(dir, path)], err = os.Readlink(path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
