package lower

import "testing"

func TestExecuteProcessDriverBasename(t *testing.T) {
	for arg0, want := range map[string]string{
		"":                                 "",
		"cmake":                            "cmake",
		"/usr/bin/cmake":                   "cmake",
		`C:\Program Files\CMake\CMAKE.EXE`: "cmake",
		// Versions of drivers that are recognized without one.
		"/usr/bin/python3":         "python3",
		"/usr/bin/python3.12":      "python3",
		"/usr/bin/python2.7":       "python2.7",
		"/usr/bin/perl5.38.2":      "perl5.38.2",
		"/usr/bin/gcc-13":          "gcc",
		"/usr/bin/g++-13.2":        "g++",
		"/usr/bin/clang-18":        "clang",
		`C:\Python\python3.12.exe`: "python3",
		// Not a version, or not a known driver.
		"gen-2.1":                 "gen-2.1",
		"config.guess":            "config.guess",
		"x86_64-linux-gnu-gcc-13": "x86_64-linux-gnu-gcc-13",
	} {
		if got := executeProcessDriverBasename(arg0); got != want {
			t.Errorf("executeProcessDriverBasename(%q) = %q, want %q", arg0, got, want)
		}
	}
}
