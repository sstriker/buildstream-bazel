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
	if err := run(directory, nil, []string{"sh", directory + "/build", "build"}); err != nil {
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
	if err := run(directory, nil, []string{"echo", "other error"}); err == nil || !strings.Contains(err.Error(), "other error") {
		t.Errorf("got %v", err)
	}
}

func TestSources(t *testing.T) {
	directory := testtree.Write(t, t.TempDir(), map[string]string{
		"elements.json": `{"elements": {"x/a.bst": {}, "y.bst:x/a.bst": {}, "z.bst": {}}}`,
		"needed.json":   `{"needed": {"y.bst:x/a.bst": ["b.bst"]}, "sources": {"gone.bst": ["a.c"], "x/a.bst": ["a.c"]}}`,
		"build": `#!/bin/sh
case "$2" in
@requested_sdk//x/a:a) echo 'NEEDED<{"needed": {"x/a.bst": ["c.bst"]}, "sources": {"x/a.bst": ["a.c", "x/*.c"]}}>' ;;
@requested_sdk//y.bst/x/a:a) echo 'NEEDED<{"needed": {"y.bst:x/a.bst": []}, "sources": {"y.bst:x/a.bst": []}}>' ;;
@requested_sdk//z:z) echo 'NEEDED<{"needed": {}, "needed_later": {"z.bst": ["b.bst"]}, "sources": {"z.bst": ["a.c"]}, "configure_sources": {"z.bst": ["v"]}}>' ;;
esac
exit 1
`,
	})
	command := []string{"sh", directory + "/build", "build"}
	if err := run(directory, []string{"x/a.bst", "y.bst:x/a.bst", "z.bst"}, command); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(directory + "/needed.json")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(strings.Fields(string(data)), ""), `{"configure_sources":{"z.bst":["v"]},"needed":{"x/a.bst":["c.bst"],"y.bst:x/a.bst":["b.bst"],"z.bst":[]},"needed_later":{"z.bst":["b.bst"]},"sources":{"x/a.bst":["a.c","x/*.c"],"z.bst":["a.c"]}}`; got != want {
		t.Errorf("got %s", got)
	}
	if err := run(directory, []string{"other.bst"}, command); err == nil {
		t.Error("this doesn't exist")
	}
}
