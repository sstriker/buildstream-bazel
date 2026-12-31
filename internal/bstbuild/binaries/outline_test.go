package binaries

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The second one is after an edit.
var outlined = []string{`
#include <string>
static int hidden(int x) { return x + 1; }
int table[8];
extern int other;
inline std::string shared(int x) { return std::string(x, 'a'); }
extern "C" int visible(int x) { return hidden(x) + table[x] + other + shared(x).size(); }
`, `
#include <string>
static int hidden(int x) { return x * 5 + 1; }
int table[9];
extern int other;
inline std::string shared(int x) { return std::string(x + 7, 'b'); }
extern "C" int visible(int x) { return other - hidden(x) - table[x] * 3 - shared(x).size(); }
`}

func TestOutline(t *testing.T) {
	directory := t.TempDir()
	run := func(command ...string) string {
		t.Helper()
		output, err := exec.Command(command[0], command[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v: %s", command, err, output)
		}
		return string(output)
	}
	for _, name := range []string{"g++", "ld", "nm", "objdump"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	write := func(name string, data []byte) string {
		t.Helper()
		full := filepath.Join(directory, name)
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	var outlines [][]byte
	actual := filepath.Join(directory, "actual.o")
	for _, code := range outlined {
		source := write("a.cc", []byte(code))
		run("g++", "-O0", "-g", "-ffunction-sections", "-c", "-o", actual, source)
		data, err := os.ReadFile(actual)
		if err != nil {
			t.Fatal(err)
		}
		outline, err := Outline(data)
		if err != nil {
			t.Fatal(err)
		}
		outlines = append(outlines, outline)
	}
	if !bytes.Equal(outlines[0], outlines[1]) {
		t.Error("the edit changes the outline")
	}
	// What programs tell about these, other than numbers.
	names := func(name string) string {
		var result []string
		for line := range strings.Lines(run("nm", "-p", name) + run("objdump", "-h", name)) {
			fields := strings.Fields(line)
			switch {
			case len(fields) == 7:
				result = append(result, fields[1])
			case strings.Contains(line, "file format"):
				result = append(result, fields[len(fields)-1])
			case len(fields) == 3 && len(fields[0]) == 16:
				result = append(result, strings.Join(fields[1:], " "))
			case strings.Contains(line, ","):
			default:
				result = append(result, strings.TrimSpace(line))
			}
		}
		return strings.Join(result, "\n")
	}
	outline := write("outline.o", outlines[1])
	if got, want := names(outline), names(actual); got != want || !strings.Contains(got, "t _ZL6hiddeni") || !strings.Contains(got, ".text._ZL6hiddeni") {
		t.Errorf("got %s\nwant %s", got, want)
	}
	// Builds combine these before they inspect them.
	other := filepath.Join(directory, "other.o")
	run("g++", "-c", "-o", other, write("b.cc", []byte("#include <string>\ninline std::string shared(int x) { return std::string(x, 'a'); }\nint other = shared(1).size();\n")))
	merged := map[string]string{}
	for _, name := range []string{outline, actual} {
		output := filepath.Join(directory, "merged.o")
		if messages := run("ld", "-r", "-o", output, name, other); messages != "" {
			t.Errorf("the linker has messages: %s", messages)
		}
		merged[name] = names(output)
	}
	if merged[outline] != merged[actual] {
		t.Errorf("merged: got %s\nwant %s", merged[outline], merged[actual])
	}
}

func TestOutlineMap(t *testing.T) {
	const text = `
 .text          0x0000000000000040      0x1a3 libx.a(a.o)
 *fill*         0x00000000000001e3        0xd
                0x0000000000000040                a
`
	if got, want := string(OutlineMap([]byte(text))), "\n .text 0x0 0x0 libx.a(a.o)\n 0x0                a\n"; got != want {
		t.Errorf("got %q", got)
	}
}
