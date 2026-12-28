package linkflags

import "testing"

func TestIsSharedOnly(t *testing.T) {
	shared := []string{
		"-Wl,--version-script,foo.map", "-Wl,--version-script=foo.map",
		"-Wl,-soname,libfoo.so.1", "-Wl,--soname=libfoo",
		"-Wl,--retain-symbols-file=syms.txt", "-shared",
		"-Wl,-version-script,foo.map", "-Wl,--dynamic-list=foo.list",
	}
	for _, tok := range shared {
		if !IsSharedOnly(tok) {
			t.Errorf("IsSharedOnly(%q) = false, want true", tok)
		}
	}
	for _, tok := range []string{"-lfoo", "-Wl,-z,defs", "-L/usr/lib", "--version-script", "-Wl,--as-needed"} {
		if IsSharedOnly(tok) {
			t.Errorf("IsSharedOnly(%q) = true, want false", tok)
		}
	}
}
