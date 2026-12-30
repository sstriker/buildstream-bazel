package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFindInputs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	copies := t.TempDir()
	for _, name := range []string{"d/a.xml", "d/b.txt", "d/sub/c.xml", "d/sub/deep/d.xml", "elsewhere/e.xml", "other/f.xml"} {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// One that is part of an artifact has another name.
	if err := os.Link(root+"/d/a.xml", root+"/artifact"); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"d/link.xml": "../elsewhere/e.xml", "d/broken.xml": "none", "d/loop": ".", "l": "d", "d/self.xml": "self.xml", "d/more": root + "/other",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		pattern      string
		files, links []string
	}{
		{"d/*.xml", []string{"d/a.xml", "elsewhere/e.xml"}, []string{"d/broken.xml", "d/link.xml", "d/self.xml"}},
		{"l/a.xml", []string{"d/a.xml"}, []string{"l"}},
		{"none/*", nil, nil},
		{"d/a.xml/**", nil, nil},
		{"*/sub/*.xml", []string{"d/sub/c.xml"}, []string{"l"}},
		{"d/**/*.xml", []string{"d/a.xml", "d/sub/c.xml", "d/sub/deep/d.xml", "elsewhere/e.xml", "other/f.xml"},
			[]string{"d/broken.xml", "d/link.xml", "d/loop", "d/more", "d/self.xml"}},
		{"d/sub/**", []string{"d/sub/c.xml", "d/sub/deep/d.xml"}, nil},
	} {
		t.Run(test.pattern, func(t *testing.T) {
			in, err := findInputs(copies, []string{filepath.Join(root, test.pattern)}, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for name, target := range in.Links {
				rel, _ := filepath.Rel(root, name)
				got[rel] = target
			}
			want := map[string]string{}
			for _, name := range test.links {
				want[name] = links[name]
			}
			if !maps.Equal(got, want) {
				t.Errorf("links: got %q, want %q", got, want)
			}
			var files []string
			for name, file := range in.Files {
				rel, _ := filepath.Rel(root, name)
				files = append(files, rel)
				if (file.Copy == "") != (rel == "d/a.xml") {
					t.Errorf("copy of %s: %q", rel, file.Copy)
				}
				if file.Copy != "" {
					if body, err := os.ReadFile(filepath.Join(copies, file.Copy)); err != nil || string(body) != rel {
						t.Errorf("copy of %s has %q, %v", rel, body, err)
					}
				}
			}
			slices.Sort(files)
			if !slices.Equal(files, test.files) {
				t.Errorf("files: got %q, want %q", files, test.files)
			}
		})
	}
	info, err := os.Lstat(root + "/d/b.txt")
	if err != nil {
		t.Fatal(err)
	}
	in, err := findInputs(copies, []string{root + "/d/b.txt"}, map[identity]string{identify(info): "/original"})
	if err != nil {
		t.Fatal(err)
	}
	if file := in.Files[root+"/d/b.txt"]; file.Placeholder != "/original" || file.Copy != "" {
		t.Errorf("placeholder: got %+v", file)
	}
	if in, err := findInputs(copies+"/none", []string{"/*"}, nil); in != nil || err != nil {
		t.Errorf("without a directory for copies: got %v, %v", in, err)
	}
}
