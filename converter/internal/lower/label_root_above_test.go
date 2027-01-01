package lower

import (
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/fileapi"
)

// LLVM's CMake project is llvm/, and its sources are also in directories next to that.
func TestSourcesBesideTopLevelDirectory(t *testing.T) {
	const top = "/s/project/llvm"
	for in, want := range map[string]string{
		top + "/include/a.td":                            "llvm/include/a.td",
		"/s/project/clang/lib/../include/b.td":           "clang/include/b.td",
		"/b/tools/c.inc":                                 "tools/c.inc",
		"/usr/include/d.h":                               "d.h",
		"/s/project/clang/include/clang/Basic/../e.html": "clang/include/clang/e.html",
	} {
		if got := normalizeInput(in, top, "/b", "llvm"); got != want {
			t.Errorf("%s became %s instead of %s", in, got, want)
		}
	}

	command := "/b/bin/tblgen -I /s/project/clang/lib/AST/../../include/ -I" + top + "/include /s/project/clang/a.td -o /b/./lib/../lib/a.inc -DROOT=/s/project"
	want := "bin/tblgen -I elements/l/clang/include -Ielements/l/llvm/include elements/l/clang/a.td -o lib/a.inc -DROOT=elements/l"
	if got := rewriteGenruleCmd(command, top, "/b", "llvm", "elements/l"); got != want {
		t.Errorf("got %s, want %s", got, want)
	}

	cfg := fileapi.Configuration{Directories: []fileapi.ConfigDirectory{{Source: "lib"}, {Source: "/s/project/clang/lib"}, {Source: "/other"}}}
	for index, want := range []string{"llvm/lib", "clang/lib", ""} {
		if got := subPackageDir(cfg, index, top, "/s/project"); got != want {
			t.Errorf("directory %d is in package %q instead of %q", index, got, want)
		}
	}
	if got, ok := subPackageDirFromFile("/s/project/clang/lib/CMakeLists.txt", top, "/s/project"); !ok || got != "clang/lib" {
		t.Errorf("got %q", got)
	}
}

func TestAnchorTopLevelDirs(t *testing.T) {
	outs := []string{"bin/scan-build", "share/man/man1/scan-build.1"}
	for command, want := range map[string]string{
		"mkdir -p bin && cp src/scan-build bin/":   "mkdir -p $(RULEDIR)/bin && cp src/scan-build $(RULEDIR)/bin/",
		"mkdir -p bin && cp src/bin/x bin/x bin.h": "mkdir -p $(RULEDIR)/bin && cp src/bin/x bin/x bin.h",
		"make bin lib/": "make bin lib/",
	} {
		if got := anchorTopLevelDirs(command, outs); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}

func TestWorkingDirectoryBesideTopLevelDirectory(t *testing.T) {
	g := mustParseNinja(t, `rule CUSTOM_COMMAND
  command = $COMMAND
build lib/Logger.inc: CUSTOM_COMMAND /s/project/clang/bundle.py /s/project/clang/lib/Logger.js
  COMMAND = cd /s/project/clang/lib && python3 /s/project/clang/bundle.py /b/lib/Logger.inc Logger.js
`)
	cc := &codegenContext{OutToGenrule: map[string]string{}}
	got := lowerStandaloneCustomCommands(g, nil, "/s/project/llvm", "/b", "llvm", "elements/l", nil, standaloneTraceContext{}, nil, cc)
	want := `( cd "$$tmp/clang/lib" && python3 $$root/elements/l/clang/bundle.py $$bld/lib/Logger.inc Logger.js ) && mkdir -p "$(RULEDIR)/lib" && cp "$$bld/lib/Logger.inc" "$(RULEDIR)/lib/Logger.inc"`
	if len(got) != 1 || !strings.HasSuffix(got[0].GenruleCmd, want) {
		t.Errorf("got %+v, want %s", got, want)
	}
}
