package cli

import (
	"reflect"
	"strings"
	"testing"
)

func TestApplyCMakeCommand(t *testing.T) {
	for command, want := range map[string]Args{
		"-B_build -H. -GNinja -DCMAKE_BUILD_TYPE=Debug -DA:PATH=x -D B=y=z -Wno-dev": {
			SourceRoot: "/src", BuildType: "Debug", CmakeDefines: []string{"A:PATH=x", "B=y=z"}},
		"-B _build -G Ninja -S sub --log-level=ERROR": {SourceRoot: "/src/sub"},
		"../other": {SourceRoot: "/other"},
	} {
		var got Args
		if err := applyCMakeCommand(&got, strings.Fields(command), "/src"); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %+v, want %+v", command, got, want)
		}
	}
	for _, command := range []string{"-D", "-C cache.cmake .", "--toolchain x"} {
		if err := applyCMakeCommand(&Args{}, strings.Fields(command), "/src"); err == nil {
			t.Errorf("%s: expected an error", command)
		}
	}
}
