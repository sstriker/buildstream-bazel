package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/ir"
)

// recordFixture adds what processes did to a builtTreeFixture.
type recordFixture struct {
	*builtTreeFixture
	processes []*tracedProcess
	standIns  []string
	order     int64
}

func newRecordFixture(t *testing.T, files ...string) *recordFixture {
	r := &recordFixture{builtTreeFixture: newBuiltTreeFixture(t, files...)}
	r.process(0, "make")
	return r
}

// process adds one that performs accesses such as "read x.y". It returns its ID.
func (r *recordFixture) process(parent int, command string, accesses ...string) int {
	p := &tracedProcess{ID: len(r.processes) + 1, Parent: parent, Process: 100 + len(r.processes), Directory: r.root, Arguments: strings.Split(command, " ")}
	p.Program = p.Arguments[0]
	if !strings.Contains(p.Program, "/") {
		p.Program = "/usr/bin/" + p.Program
	}
	for _, a := range accesses {
		kind, path, _ := strings.Cut(a, " ")
		r.order++
		p.Files = append(p.Files, tracedAccess{Order: r.order, Path: path, Kind: kind})
	}
	r.processes = append(r.processes, p)
	return p.ID
}

// standIn tells that a process was compiler-stand-in.
func (r *recordFixture) standIn(id int, inputs ...string) {
	p := r.processes[id-1]
	line, err := json.Marshal(map[string]any{"pid": p.Process, "argv": p.Arguments, "inputs": append([]string{}, inputs...)})
	if err != nil {
		r.t.Fatal(err)
	}
	r.standIns = append(r.standIns, string(line))
}

func (r *recordFixture) convert() (map[string]ir.Target, []string) {
	r.t.Helper()
	tree := r.loaded("")
	return r.builtTreeFixture.convert(tree), tree.needed
}

func (r *recordFixture) loaded(sources string) *builtTree {
	r.t.Helper()
	directory := r.t.TempDir()
	var lines strings.Builder
	for _, p := range r.processes {
		line, err := json.Marshal(p)
		if err != nil {
			r.t.Fatal(err)
		}
		lines.Write(append(line, '\n'))
	}
	r.write(directory+"/processes", lines.String())
	r.write(directory+"/stand_ins", strings.Join(r.standIns, "\n"))
	tree := r.tree()
	if err := tree.loadProcesses([]string{directory + "/processes"}, directory+"/stand_ins", sources); err != nil {
		r.t.Fatal(err)
	}
	return tree
}

func TestGenerated(t *testing.T) {
	// The script renames what the tool creates, like ylwrap. Another command
	// changes it afterwards.
	r := newRecordFixture(t, "src/x.y", "wrap", "src/x.h", "x.c", "x.h", "main.c", "main")
	r.write(r.root+"/x.c", "#include \"x.h\"\n#include \"src/x.h\"\n")
	r.write(r.root+"/main.c", "#include \"x.h\"\n")
	sh := r.process(1, "/bin/sh wrap src/x.y", "read wrap")
	r.standIn(r.process(sh, "bison -o tmp1/x.c src/x.y", "read src/x.y", "write tmp1/x.c", "write tmp1/x.h"), "src/x.y")
	r.process(sh, "mv tmp1/x.c x.c.tmp", "read tmp1/x.c", "remove tmp1/x.c", "write x.c.tmp")
	r.process(sh, "mv tmp1/x.h x.h", "read tmp1/x.h", "remove tmp1/x.h", "write x.h")
	r.process(1, "/bin/sh -c 'sed$'", "read x.c.tmp", "write x.c", "remove x.c.tmp")
	r.run("", "gcc -I. main.c x.c -o main")
	for _, name := range []string{"main.c", "x.c", "x.h", "src/x.h"} {
		r.read(name)
	}
	targets, needed := r.convert()
	expectList(t, "needed sources", needed)
	expectList(t, "inputs of code", targets["generate_x.c_inputs"].Srcs, "src/x.y", "wrap")
	expectList(t, "outputs", targets["generate_x.c"].GenruleOuts, "x.c")
	expectList(t, "outputs", targets["generate_x.h"].GenruleOuts, "x.h")
	command := targets["generate_x.c"].GenruleCmd
	first, second := strings.Index(command, "/bin/sh wrap src/x.y"), strings.Index(command, `/bin/sh -c ''\''sed$$'\'''`)
	if first < 0 || second < first {
		t.Errorf("command = %s", command)
	}
	if strings.Contains(targets["generate_x.h"].GenruleCmd, "sed") {
		t.Errorf("the header doesn't need all commands: %s", targets["generate_x.h"].GenruleCmd)
	}
	expectList(t, "copts", targets["main"].Copts,
		"-Ielements/x", "-I$(BINDIR)/elements/x", "-iquote", "elements/x", "-iquote", "$(BINDIR)/elements/x")
}

func TestGenerated_ByProgram(t *testing.T) {
	r := newRecordFixture(t, "gen.c", "gen", "data", "x.c", "x")
	r.process(1, "/bin/sh -c sed", "read data", "write data.tmp")
	r.standIn(r.process(1, "gperf --output-file=tables data", "read data", "write tables"), "data")
	r.write(r.root+"/tables", "")
	r.process(1, r.root+"/gen tables", "read tables", "write x.c")
	r.run("", "gcc gen.c -o gen")
	r.run("", "gcc x.c -o x")
	targets, needed := r.convert()
	expectList(t, "needed sources", needed)
	expectList(t, "sources", targets["generate_x.c"].Srcs, ":generate_x.c_inputs", ":gen")
	expectList(t, "inputs", targets["generate_x.c_inputs"].Srcs, "tables")
	expectList(t, "inputs", targets["generate_tables_inputs"].Srcs, "data")
	if command := targets["generate_x.c"].GenruleCmd; !strings.Contains(command, "cp -pL $(execpath :gen) $$tree/gen") {
		t.Errorf("command = %s", command)
	}
}

func TestGenerated_ConflictingHeaders(t *testing.T) {
	// To search the directory of the source for quoted includes would have main.c
	// find another header.
	r := newRecordFixture(t, "src/x.y", "src/x.c", "src/x.h", "src/other.h", "include/other.h", "main.c", "main")
	r.write(r.root+"/src/x.c", "#include \"x.h\"\n")
	r.write(r.root+"/main.c", "#include \"other.h\"\n")
	r.standIn(r.process(1, "bison -o src/x.c src/x.y", "read src/x.y", "write src/x.c"), "src/x.y")
	r.run("", "gcc -Iinclude -Isrc main.c src/x.c -o main")
	for _, name := range []string{"src/x.h", "src/other.h", "include/other.h"} {
		r.read(name)
	}
	_, needed := r.convert()
	expectList(t, "needed sources", needed, "src/x.y")
}

func TestProfile(t *testing.T) {
	r := newRecordFixture(t)
	sources := t.TempDir()
	for _, name := range []string{"a.c", "doc/a.1", "doc/b.txt", "gen.py"} {
		r.write(sources+"/"+name, "")
	}
	step := r.process(1, "/bin/sh -c 'python3 gen.py > x'")
	script := r.process(step, "python3 gen.py", "read gen.py", "write x")
	r.processes[script-1].Processor, r.processes[script-1].End = 40, 50
	replaced := r.process(1, r.root+"/tool", "read x")
	compiler := r.process(replaced, "cc1 a.c", "read a.c")
	r.processes[compiler-1].Processor = 90
	actual := r.process(replaced, r.root+"/tool", "read x")
	r.processes[actual-1].Replaces, r.processes[actual-1].Processor, r.processes[actual-1].End = true, 100, 70
	r.process(1, "install doc/a.1 /usr", "read doc/a.1")
	r.run("", "true")
	tree := r.loaded(sources)
	r.builtTreeFixture.convert(tree)
	p, err := tree.processes.profile()
	if err != nil {
		t.Fatal(err)
	}
	if got := *p.Programs[0]; got.Name != "tool" || got.Processor != 100 || got.Compiling != 90 || got.Elapsed != 70 || got.Runs != 1 {
		t.Errorf("tool = %+v", got)
	}
	if got := *p.Programs[1]; got.Name != "gen.py" || got.Processor != 40 || got.Written != 1 {
		t.Errorf("script = %+v", got)
	}
	if p.Sources != 4 || p.Compiled != 1 || p.Unread["doc/*.txt"] != 1 || p.Copied["doc/*.1"] != 1 || len(p.Unread)+len(p.Copied) != 2 {
		t.Errorf("sources = %+v", p)
	}
}

func TestGenerated_Impossible(t *testing.T) {
	for _, test := range []struct {
		name   string
		add    func(r *recordFixture)
		needed []string
	}{
		{"read by make", func(r *recordFixture) {
			r.processes[0].Files = append(r.processes[0].Files, tracedAccess{Order: 1000, Path: "x.c", Kind: "read"})
		}, []string{"x.y"}},
		{"changed later", func(r *recordFixture) {
			r.process(1, "touch x.y", "update x.y")
		}, []string{"x.y"}},
		{"not a recipe", func(r *recordFixture) {
			r.standIn(r.process(0, "help2man x", "write x.1"))
		}, []string{"*"}},
		{"nothing", func(*recordFixture) {}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRecordFixture(t, "x.y", "x.c", "x")
			r.standIn(r.process(1, "bison -o x.c x.y", "read x.y", "write x.c"), "x.y")
			test.add(r)
			r.run("", "gcc x.c -o x")
			_, needed := r.convert()
			expectList(t, "needed sources", needed, test.needed...)
		})
	}
}

// TestGenerated_Command runs a rule in a directory like the one that Bazel has.
func TestGenerated_Command(t *testing.T) {
	r := newRecordFixture(t, "sub/x.y", "x.c", "x")
	r.write(r.root+"/sub/x.y", "it's $HOME")
	id := r.process(1, "/bin/sh", "read sub/x.y", "write x.c")
	// Quotes, dollar signs and absolute paths all have to survive.
	r.processes[id-1].Arguments = []string{"/bin/sh", "-c", `cat "$1" > ../x.c; echo "'$X'" >> ../x.c`, "sh", r.root + "/sub/x.y"}
	r.processes[id-1].Environment = map[string]string{"X": "a b", "CC": "gcc"}
	r.processes[id-1].Directory = r.root + "/sub"
	r.standIn(id, "sub/x.y")
	r.run("", "gcc x.c -o x")
	targets, _ := r.convert()
	rule := targets["generate_x.c"]
	if strings.Contains(rule.GenruleCmd, "gcc") {
		t.Errorf("command = %s", rule.GenruleCmd)
	}
	execroot := t.TempDir()
	r.write(execroot+"/elements/x/sub/x.y", "it's $HOME")
	command := strings.NewReplacer("$(execpaths :generate_x.c_inputs)", "elements/x/sub/x.y", "$(execpath x.c)", "out", "$$", "$").Replace(rule.GenruleCmd)
	run := exec.Command("/bin/sh", "-c", command)
	run.Dir = execroot
	if output, err := run.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	got, err := os.ReadFile(filepath.Join(execroot, "out"))
	if want := "it's $HOME'a b'\n"; err != nil || string(got) != want {
		t.Error(fmt.Sprintf("got %q, want %q", got, want), err)
	}
}

// TestGenerated_Wanted is about files that no target uses, and tools that run a program.
func TestGenerated_Wanted(t *testing.T) {
	r := newRecordFixture(t, "gen.c", "gen", "gen.1", "x.info")
	r.standIn(r.process(1, "help2man -o gen.1 ./gen", "write gen.1"))
	r.standIn(r.process(1, "makeinfo x.texi", "read x.texi", "write x.info"), "x.texi")
	r.write(r.root+"/x.texi", "")
	r.run("", "gcc gen.c -o gen")
	tree := r.loaded("")
	tree.environment.Wanted = []string{"gen.1", "x.info"}
	targets := r.builtTreeFixture.convert(tree)
	expectList(t, "needed sources", tree.needed)
	expectList(t, "sources", targets["generate_gen.1"].Srcs, ":gen")
	expectList(t, "visibility", targets["generate_gen.1"].Visibility, "//visibility:public")
	expectList(t, "inputs", targets["generate_x.info_inputs"].Srcs, "x.texi")
	if label := tree.builtBy()["gen.1"]; label != "//:gen.1" {
		t.Errorf("the manual is from %q", label)
	}
}
