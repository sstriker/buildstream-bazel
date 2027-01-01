package macros

import (
	"maps"
	"slices"
	"testing"
)

func TestNames(t *testing.T) {
	const code = `
#define BACKEND i386_ /* comment */
#define PASTE(a, b)		PASTE_1 (a, b)
#define PASTE_1(a, b)		a##b
#define RELOC_TYPES		STRINGIFIED_PASTE (BACKEND, reloc.def)
#define STRINGIFIED_PASTE(a, b)	STRINGIFY (PASTE (a, b))
#define STRINGIFY(x)		STRINGIFY_1 (x)
#define STRINGIFY_1(x)		#x
# define HEADER(name) \
	<elfutils/lib##name.h>
#define PLAIN "plain.h"
#define EITHER PLAIN
#define EITHER "other.h"
#define LOOP LOOP
#define EMPTY
#define NUMBER 1
#define ALL(...) #__VA_ARGS__
`
	d := Definitions{}
	d.Add([]byte(code))
	for expression, want := range map[string][]string{
		"RELOC_TYPES":  {`"i386_reloc.def"`},
		"HEADER(dwfl)": {"<elfutils/libdwfl.h>"},
		"HEADER (elf)": {"<elfutils/libelf.h>"},
		"EITHER":       {`"other.h"`, `"plain.h"`},
		"LOOP":         nil,
		"EMPTY":        nil,
		"NUMBER":       nil,
		"HEADER":       nil,
		"HEADER(":      nil,
		"MISSING(a)":   nil,
		"ALL(a, b.h)":  {`"a, b.h"`},
	} {
		if got := slices.Sorted(slices.Values(d.Names(expression))); !slices.Equal(got, want) {
			t.Errorf("%s: got %q", expression, got)
		}
	}
	if got, want := slices.Sorted(maps.Keys(d.Builds("RELOC_TYPES"))), []string{"BACKEND", "PASTE", "PASTE_1", "RELOC_TYPES", "STRINGIFIED_PASTE", "STRINGIFY", "STRINGIFY_1"}; !slices.Equal(got, want) {
		t.Errorf("RELOC_TYPES uses %q", got)
	}
	if got := d.Builds("PLAIN"); len(got) > 0 {
		t.Errorf("PLAIN uses %v", got)
	}
}

// TestManyDefinitions checks that this doesn't take forever.
func TestManyDefinitions(t *testing.T) {
	d := Definitions{}
	for _, name := range []string{"A", "B", "C", "D", "E"} {
		for _, body := range []string{"A B", "B C", "C D A", "D E", "E A(x)", "x", "B(A)"} {
			d.AddLine("#define " + name + " " + body)
			d.AddLine("#define " + name + "(a) a ## " + body)
		}
	}
	d.Names("A(B) C D(E)")
}

func TestIncludes(t *testing.T) {
	const code = "#include <a.h>\n # include NAME /* x */\n#include \"b.h\"\n#include HEADER(elf)\n #include is in a comment\n"
	if got, want := Includes([]byte(code)), []string{"NAME", "HEADER(elf)"}; !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
}
