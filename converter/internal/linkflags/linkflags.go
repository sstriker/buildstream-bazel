// Package linkflags classifies options of linkers.
package linkflags

import "strings"

// IsSharedOnly returns whether a link option only affects the shared library
// that gets linked with it: its name and which symbols it has. A cc_library
// passes its linkopts to everything that uses it, where these don't make sense:
// a version script fails programs that don't use all symbols that it names, like
// zlib's zlib.map does. As of CMake 4.3, -shared is also among the options.
func IsSharedOnly(option string) bool {
	if option == "-shared" {
		return true
	}
	// Linkers accept long options with a single dash as well.
	name, ok := strings.CutPrefix(option, "-Wl,-")
	if !ok {
		return false
	}
	name = strings.TrimPrefix(name, "-")
	if i := strings.IndexAny(name, ",="); i >= 0 {
		name = name[:i]
	}
	switch name {
	case "dynamic-list", "retain-symbols-file", "soname", "version-script":
		return true
	}
	return false
}
