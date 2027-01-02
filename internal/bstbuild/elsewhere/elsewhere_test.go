package elsewhere

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestChanged(t *testing.T) {
	later := time.Now().Add(time.Hour)
	for _, test := range []struct {
		name, want string
		run        func(root string) error
	}{
		{"nothing", "", func(string) error { return nil }},
		{"sources", "", func(root string) error { return os.WriteFile(root+"/build/new", nil, 0o644) }},
		{"temporary file", "", func(root string) error {
			name := root + "/usr/lib/new"
			return errors.Join(os.WriteFile(name, nil, 0o644), os.Remove(name), os.Chtimes(root+"/usr/lib", later, later))
		}},
		{"compiled Python", "", func(root string) error {
			name := root + "/usr/lib/__pycache__"
			return errors.Join(os.Mkdir(name, 0o755), os.WriteFile(name+"/a.pyc", nil, 0o644))
		}},
		{"new file", "/usr/lib", func(root string) error { return os.WriteFile(root+"/usr/lib/new", nil, 0o644) }},
		{"new directory", "/usr", func(root string) error { return os.Mkdir(root+"/usr/new", 0o755) }},
		{"new directory at the top", "/", func(root string) error { return os.Mkdir(root+"/new", 0o755) }},
		{"deleted", "/usr/lib", func(root string) error { return os.Remove(root + "/usr/lib/a") }},
		{"changed", "/usr/lib/a", func(root string) error { return os.Chtimes(root+"/usr/lib/a", later, later) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := errors.Join(os.MkdirAll(root+"/usr/lib", 0o755), os.Mkdir(root+"/build", 0o755), os.WriteFile(root+"/usr/lib/a", nil, 0o644)); err != nil {
				t.Fatal(err)
			}
			files, err := List(root, t.TempDir()+"/started", "build")
			if err != nil {
				t.Fatal(err)
			}
			files.started = time.Now().Add(time.Minute).UnixNano()
			if err := test.run(root); err != nil {
				t.Fatal(err)
			}
			got, err := files.Changed()
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
