package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/testtree"
)

func TestRun(t *testing.T) {
	directory := testtree.Write(t, t.TempDir(), map[string]string{
		"elements.json": `{"elements": {"a": {}, "b": {}, "c": {}, "d": {}}}`,
		"needed.json":   `{"groups": {"a": 32}, "needed": {"a": ["b"], "gone": [], "d": ["b", "gone"]}, "partly_known": ["a", "b", "gone"]}`,
		"build": `#!/bin/sh
case "$2" in
@needed_0//:needed) echo 'ERROR: NEEDED<{"needed": {"b": ["c", "integration:ldconfig"]}, "differences": {}}>' ;;
@needed_1//:needed) echo 'ERROR: NEEDED<{"needed": {"a": ["b"]}, "differences": {"c": ["usr/x"]}}>' >&2 ;;
*) echo 'NEEDED<{"needed": {}, "differences": {}}>' ;;
esac
exit 1
`,
	})
	if err := run(directory, []string{"sh", directory + "/build", "build"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(directory + "/needed.json")
	if err != nil {
		t.Fatal(err)
	}
	var compact map[string]any
	if err := json.Unmarshal(data, &compact); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(compact)
	if want := `{"groups":{"a":32},"needed":{"a":["b"],"b":["c","integration:ldconfig"],"d":["b"]},"partly_known":[]}`; string(got) != want {
		t.Errorf("got %s", got)
	}
	if err := run(directory, []string{"echo", "other error"}); err == nil || !strings.Contains(err.Error(), "other error") {
		t.Errorf("got %v", err)
	}
}
