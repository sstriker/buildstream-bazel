package recognize

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

var grammar = `%{
#include "ast.h"
%}
%token A
%%
s: A;
%%
int yylex(void) { return 0; } void yyerror(const char *s) {} int main(void) { return 0; }
`

var scanner = `%{
#include "ast.h"
%}
%option noyywrap nounput noinput
%%
a return 1;
%%
int main(void) { return 0; }
`

// TestStandIn compares what recognizers tell to what programs actually do.
func TestStandIn(t *testing.T) {
	for _, test := range []struct {
		command string
		// actual is what files have, if not the above.
		actual map[string]string
		// declines is whether there has to be no stand-in.
		declines bool
	}{
		{command: "bison p.y"},
		{command: "bison -d p.y"},
		{command: "bison -y -d p.y"},
		{command: "bison -ydv p.y"},
		{command: "bison -d -b out/x p.y"},
		{command: "bison -Wno-other -o out/q.c --defines=out/r.h p.y"},
		{command: "bison --defines --output=out/q.c p.y"},
		{command: "bison -o out/q.c --report=all --report-file=out/z p.y"},
		{command: "bison p.y", actual: map[string]string{"p.y": "%defines\n%verbose\n" + grammar}},
		{command: "bison p.y", actual: map[string]string{"p.y": "%output \"x.c\"\n" + grammar}, declines: true},
		{command: "bison p.y", actual: map[string]string{"p.y": "%language \"C++\"\n" + grammar}, declines: true},
		{command: "bison -L c++ p.y", declines: true},
		{command: "bison --version", declines: true},
		{command: "flex s.l"},
		{command: "flex -Ppre s.l"},
		{command: "flex -t s.l"},
		{command: "flex -CFe -o out/s.c s.l"},
		{command: "flex -8isL --outfile=out/s.c --header-file=out/s.h s.l"},
		{command: "flex s.l", actual: map[string]string{"s.l": "%option prefix=\"zz\"\n" + scanner}},
		{command: "flex s.l", actual: map[string]string{"s.l": "%option outfile=\"zz.c\"\n" + scanner}, declines: true},
		{command: "flex -+ s.l", declines: true},
		{command: "gperf -t -L ANSI-C g.gperf"},
		{command: "gperf --output-file=out/g.c -k 1,3 g.gperf"},
		{command: "help2man -N -o out/x.1 ./program"},
		{command: "help2man --no-info ./program"},
		{command: "makeinfo --no-split -o out/x.info d.texi"},
		{command: "makeinfo -I . d.texi"},
		{command: "makeinfo --html d.texi", declines: true},
	} {
		t.Run(test.command, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			files := map[string]string{
				"p.y": grammar, "s.l": scanner,
				"g.gperf": "struct k { const char *name; };\n%%\nabc\nabd\n",
				"d.texi":  "\\input texinfo\n@setfilename d.info\n@settitle D\n@node Top\n@top D\ntext\n@bye\n",
				"program": "#!/bin/sh\necho 'Usage: program'\n",
			}
			for name, body := range test.actual {
				files[name] = body
			}
			if err := os.Mkdir(filepath.Join(directory, "out"), 0o755); err != nil {
				t.Fatal(err)
			}
			for name, body := range files {
				if err := os.WriteFile(filepath.Join(directory, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			argv := strings.Fields(test.command)
			w, err := StandIn(Invocation{Driver: argv[0], Args: argv[1:], Contents: func(path string) (string, error) {
				if body, ok := files[path]; ok {
					return body, nil
				}
				return "", os.ErrNotExist
			}})
			if err != nil {
				t.Fatal(err)
			}
			if test.declines != (w == nil) {
				t.Fatalf("got %+v", w)
			}
			if w == nil {
				return
			}
			if _, err := exec.LookPath(argv[0]); err != nil {
				t.Skipf("%s is not installed", argv[0])
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Dir = directory
			var messages strings.Builder
			cmd.Stderr = &messages
			output, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, messages.String())
			}
			if (len(output) > 0) != w.Stdout {
				t.Errorf("stand-in writes to stdout: %t, but the program wrote %q", w.Stdout, output)
			}
			var written []string
			err = filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
				rel, _ := filepath.Rel(directory, path)
				if _, ok := files[rel]; err == nil && !ok && !entry.IsDir() {
					written = append(written, rel)
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(written)
			got := slices.Clone(w.Files)
			sort.Strings(got)
			if !slices.Equal(got, written) {
				t.Errorf("stand-in writes %q, but the program wrote %q", got, written)
			}
		})
	}
}

// TestStandInTools checks that all files compile, and have the function.
func TestStandInTools(t *testing.T) {
	for tool, name := range StandInTools() {
		src, err := builtinRecognizerFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if r, err := compileStarlarkRecognizer(name, src); err != nil || r.standIn == nil {
			t.Errorf("%s in %s: %v", tool, name, err)
		}
	}
	if len(StandInTools()) < 5 {
		t.Error(fmt.Sprint("missing tools: ", StandInTools()))
	}
}
