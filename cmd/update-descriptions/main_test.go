package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/files"
)

// fakeBazel has components/a.bst, which depends on components/b.bst. It logs what gets run.
const fakeBazel = `#!/bin/sh
echo "$@" >> log
case $2 in
query) echo "@@x+described_sdk//components/a:a"; echo "@@x+described_sdk//components/b:b" ;;
cquery) for name in a b; do echo "bazel-out/bin/external/x+described_sdk/components/$name/$name/description"; done ;;
info) pwd ;;
esac
`

func TestRun(t *testing.T) {
	t.Chdir(t.TempDir())
	write := func(name, contents string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(contents), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const outputs = "bazel-out/bin/external/x+described_sdk/components/"
	write("bazel", fakeBazel)
	write(outputs+"a/a/description/compiler.json", "{}")
	write(outputs+"b/b/description/introspection/build_files.json", "{}")
	write("stored/index.json", `{"elements": ["components/c"]}`)
	write("stored/components/b/introspection/obsolete.json", "{}")
	command := bazel{"./bazel", "--option"}
	if err := run(command, "stored", []string{"components/a.bst"}); err != nil {
		t.Fatal(err)
	}
	different, err := files.Different("stored", "expected")
	if err != nil {
		t.Fatal(err)
	}
	if len(different) != 3 {
		t.Errorf("there are %q", different)
	}
	index, err := os.ReadFile("stored/index.json")
	if expected := "{\n\"elements\": [\n\"components/a\",\n\"components/b\",\n\"components/c\"\n]\n}"; err != nil || string(index) != expected {
		t.Errorf("the index is %s, %v", index, err)
	}
	log, err := os.ReadFile("log")
	if expected := `--option query kind("described_element rule", deps(set(@described_sdk//components/a:a)))
--option build @described_sdk//components/a:a @described_sdk//components/b:b
--option cquery --output=files set(@described_sdk//components/a:a @described_sdk//components/b:b)
--option info execution_root
`; err != nil || string(log) != expected {
		t.Errorf("it ran %s, %v", log, err)
	}
	if status, err := store(outputs+"a/a/description", "stored/components/a"); err != nil || status != "same" {
		t.Errorf("it is %s, %v", status, err)
	}
}

func TestNothingToUpdate(t *testing.T) {
	if err := run(bazel{"false"}, t.TempDir(), nil); err == nil {
		t.Error("this succeeded")
	}
}
