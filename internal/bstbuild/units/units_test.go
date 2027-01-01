package units

import (
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func run(t *testing.T, command ...string) {
	t.Helper()
	if output, err := exec.Command(command[0], command[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%q: %v: %s", command, err, output)
	}
}

func read(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func write(t *testing.T, name, contents string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStripOptions(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "a.s", RemovableSections+"\t.text\n\t.globl\t_start\n_start:\thlt\n")
	run(t, "as", "-o", "a.o", "a.s")
	run(t, "ld", "-o", "program", "a.o")
	for _, test := range []struct{ file, options []string }{
		{[]string{"a.o"}, nil},
		{[]string{"program"}, nil},
		{[]string{"a.o", "--strip-debug"}, []string{"--strip-debug"}},
		{[]string{"program", "--strip-all"}, []string{"--strip-unneeded"}},
		{[]string{"program", "--strip-unneeded", "--remove-section=.comment"}, []string{"--strip-unneeded", "--remove-section=.comment"}},
	} {
		name := test.file[0]
		if len(test.file) > 1 {
			run(t, append([]string{"strip", "-o", "stripped", name}, test.file[1:]...)...)
			name = "stripped"
		}
		options, err := StripOptions(read(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(options, test.options) {
			t.Errorf("%q yields %q instead of %q", test.file, options, test.options)
		}
	}
}

// TestIsPlaceholder has what the commands of most elements of freedesktop-sdk do.
func TestIsPlaceholder(t *testing.T) {
	t.Chdir(t.TempDir())
	write(t, "a.s", "\t.section\t"+PlaceholderSection+",\"a\",@progbits\n\t.asciz\t\""+Marker+strings.Repeat("0", 32)+"\"\n"+RemovableSections)
	write(t, "b.s", "\t.text\n\tret\n")
	for _, name := range []string{"a", "b"} {
		run(t, "as", "-o", name+".o", name+".s")
		run(t, "ld", "-shared", "-o", name+".so", name+".o")
		run(t, "objcopy", "--only-keep-debug", name+".so", name+".debug")
	}
	for name, expected := range map[string]bool{"a.so": true, "a.debug": true, "b.so": false, "b.debug": false, "a.s": false} {
		if IsPlaceholder(read(t, name)) != expected {
			t.Errorf("%s: this isn't %v", name, expected)
		}
	}
	if Markers.Match(read(t, "a.debug")) {
		t.Error("the marker is still there")
	}
}

func TestArchiveMembers(t *testing.T) {
	t.Chdir(t.TempDir())
	const long = "a_name_that_does_not_fit.o"
	const exact = "characters_15.o"
	write(t, "a.o", "odd")
	write(t, long, "even")
	write(t, exact, "exact")
	for _, options := range []string{"rc", "rcT"} {
		run(t, "ar", options, options+".a", "a.o", long, exact)
		data := read(t, options+".a")
		if !IsArchive(data) {
			t.Errorf("%s isn't an archive", options)
		}
		members, err := ArchiveMembers(options+".a", data)
		if err != nil {
			t.Fatal(err)
		}
		want := []Member{{"a.o", []byte("odd")}, {long, []byte("even")}, {exact, []byte("exact")}}
		if !reflect.DeepEqual(members, want) {
			t.Errorf("%s has %q instead of %q", options, members, want)
		}
	}
}

func TestWriter(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, directory := range []string{"state", "state/recipes", "state/headers", "state/contents"} {
		if err := os.Mkdir(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Two builds of the same differ in names that are chosen at random.
	recipe := func(random string) string {
		return `{"driver": "/usr/bin/gcc", "compiler": "/usr/libexec/cc1", "args": ["/build/a.c", "-o", "/tmp/cc` + random + `.s"], "output": 2,
			"directory": "/build", "environment": ["PATH=/usr/bin", "MAKELEVEL=1"], "source": "/build/a.c", "headers": "h", "files": {"a.ver": "old"}}`
	}
	write(t, "state/recipes/1", recipe("AbCdEf"))
	write(t, "state/recipes/2", recipe("123456"))
	write(t, "state/headers/h", "/usr/include/\n/usr/include/a.h\n")
	write(t, "state/contents/old", "")
	var located []string
	w, err := NewWriter("units", "state", "/build", func(name string) (File, error) {
		located = append(located, name)
		return File{Source: name}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	w.Replaced = map[string][]byte{"/build/a.ver": []byte("new")}
	var ids []string
	for _, name := range []string{"1", "2"} {
		id, err := w.addRecipe(name)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if ids[0] != ids[1] {
		t.Error("recipes that do the same differ")
	}
	if !slices.Equal(located, []string{"/build/a.c", "/usr/include/a.h"}) {
		t.Errorf("located %q", located)
	}
	recipes, err := LoadRecipes("units")
	if err != nil {
		t.Fatal(err)
	}
	r := recipes[ids[0]]
	if len(recipes) != 1 || !slices.Equal(r.Environment, []string{"PATH=/usr/bin"}) {
		t.Errorf("unexpected recipes: %v", recipes)
	}
	if got := string(read(t, "units/contents/"+r.Files["a.ver"])); got != "new" {
		t.Errorf("a.ver has %q", got)
	}
	w.Replaced["/build/a.ver"] = nil
	w.ids = map[string]string{}
	if _, err := w.addRecipe("1"); err == nil {
		t.Error("a recipe refers to a file that is gone")
	}
}

// TestIncluded has recipes of which the headers are separate, and differ if a build runs again.
func TestIncluded(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, directory := range []string{"state/headers", "state/" + Included} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, "state/headers/a", "/build/a.h")
	write(t, "state/headers/b", "/build/a.h\n/build/b.h")
	write(t, "state/"+Included+"/once", "b\nb\n")
	write(t, "state/"+Included+"/twice", "b\na\n")
	for name, want := range map[string]string{"never": "", "once": "b", "twice": Digest([]byte("/build/a.h\n/build/b.h"))} {
		got, err := (&Writer{State: "state"}).includedBy(name)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s has list %q instead of %q", name, got, want)
		}
		if got != "" {
			read(t, "state/headers/"+got)
		}
	}
}

// TestDescribePart describes the placeholder for a static library that is an output of a crate.
func TestDescribePart(t *testing.T) {
	t.Chdir(t.TempDir())
	const id = "0123456789abcdef0123456789abcdef"
	write(t, PartMember, "\x7fELF"+Marker+id+"\n")
	run(t, "ar", "rc", "x.a", PartMember)
	input, err := Describe("/build/x.a", read(t, "x.a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if input.Archive || !slices.Equal(input.Recipes, []string{id}) || input.Path != "/build/x.a" {
		t.Errorf("unexpected input: %+v", input)
	}
}
