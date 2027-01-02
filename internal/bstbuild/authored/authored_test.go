package authored

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/assemble"
)

func TestDescribe(t *testing.T) {
	root := t.TempDir()
	for name, contents := range map[string]string{"a.h": "header", "liba.so": "library", "a": "program"} {
		if err := os.WriteFile(root+"/"+name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	installed := &Installed{
		Directories: []string{"/var/lib/a"},
		Files: map[string]File{
			"/usr/include/a.h": {Source: root + "/a.h"}, "usr/lib/liba.so.1": {Mode: "0755"}, "/usr/bin/a": {Mode: "0755"}, "/usr/share/data": {},
		},
		Links:  map[string]string{"/usr/lib/liba.so": "liba.so.1"},
		Public: map[string]any{"integration-commands": []any{"ldconfig"}},
	}
	if err := Describe(installed, root+"/interface"); err != nil {
		t.Fatal(err)
	}
	a, err := artifact.Load(root + "/interface")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"usr/lib/liba.so.1": "library", "usr/bin/a": "program", "usr/share/data": "file"}; !reflect.DeepEqual(a.Interface.Placeholders, want) {
		t.Errorf("placeholders are %v", a.Interface.Placeholders)
	}
	if !artifact.Exists(root + "/interface/complete") {
		t.Error("the interface isn't complete")
	}
	built := map[string]string{"usr/lib/liba.so.1": root + "/liba.so", "usr/bin/a": root + "/a", "usr/share/data": root + "/a"}
	if err := assemble.Assemble(root+"/interface", built, root+"/artifact"); err != nil {
		t.Fatal(err)
	}
	if a, err = artifact.Load(root + "/artifact"); err != nil {
		t.Fatal(err)
	}
	if a.Interface != nil || a.Links["usr/lib/liba.so"] != "liba.so.1" || len(a.IntegrationCommands()) != 1 || !strings.Contains(strings.Join(a.Directories, " "), "var/lib/a") {
		t.Errorf("got %+v", a)
	}
	for name, want := range map[string]string{"usr/include/a.h": "header", "usr/bin/a": "program"} {
		if data, err := os.ReadFile(root + "/artifact/files/" + name); err != nil || string(data) != want {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
	}
	if info, err := os.Stat(root + "/artifact/files/usr/bin/a"); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("mode is %v, %v", info.Mode(), err)
	}
}

func TestDescribeRefuses(t *testing.T) {
	root := t.TempDir()
	for name, file := range map[string]File{"/": {}, "/usr/../../x": {}, "usr/share/all": {Source: root}, "usr/bin/a": {Mode: "x"}} {
		if err := Describe(&Installed{Files: map[string]File{name: file}}, root+"/output"); err == nil {
			t.Errorf("%s isn't an error", name)
		}
	}
}
