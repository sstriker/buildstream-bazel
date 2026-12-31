package main

import (
	"os"
	"testing"
)

func TestCountReports(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("conversion", 0o755); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{
		"rejections.json": `[{"code": "a", "message": "x doesn't exist on disk; treated as empty"}, {"code": "b", "message": "y"}]`,
		"coverage.json":   `null`,
		"todos.json":      `{"version": 1, "todos": [{"id": "id"}, {"id": "2"}, {"id": "3"}]}`,
	} {
		if err := os.WriteFile("conversion/"+name, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	result, err := countReports()
	if err != nil {
		t.Fatal(err)
	}
	if expected := (survey{Status: "ok", Rejections: 2, Blocking: 1, Todos: 3}); *result != expected {
		t.Errorf("%+v instead of %+v", *result, expected)
	}
}
