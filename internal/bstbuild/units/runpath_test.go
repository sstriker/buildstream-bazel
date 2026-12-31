package units

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// linkWith returns a library that searches a directory for others.
func linkWith(t *testing.T, name, source, runpath string) []byte {
	t.Helper()
	write(t, name+".c", source)
	args := []string{"gcc", "-shared", "-fPIC", "-nostdlib", "-o", name, name + ".c"}
	if runpath != "" {
		args = append(args, "-Wl,-rpath,"+runpath)
	}
	run(t, args...)
	return read(t, name)
}

func TestRunpath(t *testing.T) {
	if _, err := exec.LookPath("gcc"); err != nil {
		t.Skip(err)
	}
	t.Chdir(t.TempDir())
	const original = "/build/first:/build/second"
	placeholder := linkWith(t, "placeholder", "int x;\n", original)
	actual := linkWith(t, "actual", "int x(void) { return 1; }\nint y;\n", original)
	if got, err := RunpathOf(placeholder); err != nil || got != original {
		t.Fatalf("the directories are %q: %v", got, err)
	}
	if change, err := changedRunpath(placeholder, original); err != nil || change != nil {
		t.Errorf("nothing changed, rather than %v: %v", change, err)
	}
	if plain := linkWith(t, "plain", "int x;\n", ""); true {
		if change, err := changedRunpath(plain, ""); err != nil || change != nil {
			t.Errorf("nothing changed, rather than %v: %v", change, err)
		}
	}
	for _, want := range []*Runpath{{Value: "/usr/lib/x"}, {Value: "/usr/lib/x", Cleared: true}, {}, {Cleared: true}} {
		edited, err := want.Apply(placeholder)
		if err != nil {
			t.Fatal(err)
		}
		found, err := changedRunpath(edited, original)
		if err != nil || found == nil || *found != *want {
			t.Fatalf("found %v instead of %v: %v", found, want, err)
		}
		result, err := found.Apply(actual)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := RunpathOf(result); err != nil || got != want.Value {
			t.Errorf("the directories are %q instead of %q: %v", got, want.Value, err)
		}
		if bytes.Contains(result, []byte("second")) == want.Cleared {
			t.Errorf("%v leaves something else of the original", want)
		}
		write(t, "result", string(result))
		output, err := exec.Command("readelf", "-dW", "result").CombinedOutput()
		if err != nil || strings.Contains(string(output), "PATH") != (want.Value != "") {
			t.Errorf("readelf: %v: %s", err, output)
		}
	}
	if _, err := (&Runpath{Value: strings.Repeat("x", 100)}).Apply(actual); err == nil {
		t.Error("this overwrote what follows")
	}
}
