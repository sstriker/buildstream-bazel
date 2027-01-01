package configure

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sstriker/buildstream-bazel/internal/bstbuild"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/artifact"
	"github.com/sstriker/buildstream-bazel/internal/bstbuild/introspect"
)

func TestCheckElsewhere(t *testing.T) {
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
		{"deleted", "/usr/lib", func(root string) error { return os.Remove(root + "/usr/lib/a") }},
		{"changed", "/usr/lib/a", func(root string) error { return os.Chtimes(root+"/usr/lib/a", later, later) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage, err := artifact.NewTree(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(os.MkdirAll(stage.Root+"/usr/lib", 0o755), os.WriteFile(stage.Root+"/usr/lib/a", nil, 0o644)); err != nil {
				t.Fatal(err)
			}
			c := &configuration{Conversion: &introspect.Conversion{Observer: &bstbuild.Observer{Build: &bstbuild.Build{
				Element: &bstbuild.Element{BuildRoot: "/build"}, Stage: stage,
			}}}}
			if err := c.listElsewhere(); err != nil {
				t.Fatal(err)
			}
			c.started = time.Now().Add(time.Minute).UnixNano()
			if err := test.run(stage.Root); err != nil {
				t.Fatal(err)
			}
			got := ""
			if err := c.checkElsewhere(); err != nil {
				got = strings.TrimPrefix(err.Error(), "commands change ")
			}
			if got != test.want {
				t.Errorf("got %q, want %q", got, test.want)
			}
		})
	}
}
