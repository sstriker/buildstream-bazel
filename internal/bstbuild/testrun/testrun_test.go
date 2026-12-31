package testrun

import (
	"reflect"
	"testing"
)

func TestMakes(t *testing.T) {
	const trace = `cwd:"/src/x"  execve("/usr/bin/make", ["make", "-j4", "--no-print-directory", "CC=gcc -m32"], 0x0) = 0
cwd:"/src/x/lib"  execve("/usr/bin/make", ["make", "all-am"], 0x0) = 0
cwd:"/src/x"  execve("/usr/bin/make", ["make", "-j1", "DESTDIR=/install", "install"], 0x0) = 0
cwd:"/src/y"  execve("/usr/bin/gcc", ["gcc", "-c", "make"], 0x0) = 0
cwd:"/src"  execve("/usr/bin/gmake", ["gmake", "-C", "z", "-fMakefile.gnu", "-f", "other.mk", "V=1", "lib"], 0x0) = 0
cwd:"/src/w"  execve("/usr/bin/make", ["make", "-f", "confmf", "s=am__doit"], 0x0) = 0
cwd:"/src/w"  execve("/usr/bin/make", ["make", "--version"], 0x0) = 0
`
	want := []Make{
		{"/src/x", []string{"make", "-j4", "--no-print-directory", "CC=gcc -m32"}},
		{"/src/z", []string{"gmake", "-f", "Makefile.gnu", "-f", "other.mk", "V=1"}},
	}
	if got := Makes(trace); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
