package main

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"testing"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func writeModule(t *testing.T, index int, prefix string, files map[string]string) {
	t.Helper()
	directory := fmt.Sprintf("download/%d", index)
	check(t, os.MkdirAll(directory, 0o755))
	file, err := os.Create(directory + "/file")
	check(t, err)
	writer := zip.NewWriter(file)
	for name, content := range files {
		w, err := writer.Create(prefix + name)
		check(t, err)
		_, err = io.WriteString(w, content)
		check(t, err)
	}
	check(t, writer.Close())
	check(t, file.Close())
}

func TestVendor(t *testing.T) {
	t.Chdir(t.TempDir())
	check(t, os.Mkdir("output", 0o755))
	check(t, os.WriteFile("output/go.mod", []byte(`module example.com/main

require (
	example.com/a v1.0.0
	example.com/old v1.0.0
)

replace example.com/old v1.0.0 => example.com/new v2.0.0
`), 0o644))
	writeModule(t, 0, "example.com/a@v1.0.0/", map[string]string{"go.mod": "module example.com/a\n\ngo 1.21\n", "a.go": "", "sub/b.go": "", "doc/text": ""})
	writeModule(t, 1, "example.com/new@v2.0.0/", map[string]string{"new.go": ""})
	writeModule(t, 2, "example.com/indirect@v1.0.0/", map[string]string{"c.go": ""})
	check(t, vendor([]module{{"example.com/a", "v1.0.0"}, {"example.com/new", "v2.0.0"}, {"example.com/indirect", "v1.0.0"}}, "download", "output"))
	want := `# example.com/a v1.0.0
## explicit; go 1.21
example.com/a
example.com/a/sub
# example.com/old v1.0.0 => example.com/new v2.0.0
## explicit
example.com/old
# example.com/indirect
example.com/indirect
`
	if got, err := os.ReadFile("output/vendor/modules.txt"); err != nil || string(got) != want {
		t.Errorf("modules.txt is:\n%s\ninstead of:\n%s(%v)", got, want, err)
	}
}
