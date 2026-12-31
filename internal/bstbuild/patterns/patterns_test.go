package patterns

import (
	"slices"
	"testing"
)

func TestIncludeDirectories(t *testing.T) {
	const file = `prefix=/usr
libdir = ${prefix}/lib
includedir=${prefix}/include

Cflags: -I${includedir}/a -DX -I "${libdir}/a/include" -I${unknown}/b/..
Libs: -L${libdir}`
	if result := IncludeDirectories(file); !slices.Equal(result, []string{"/usr/include/a", "/usr/lib/a/include", "/"}) {
		t.Errorf("%q", result)
	}
}

func TestIncludes(t *testing.T) {
	const code = "#include <b.h>\n  #  include \"a/a.h\" // c\n#include_next <b.h>\n#import <d>\nx #include <e.h>\n#include MACRO\n"
	if result := Includes([]byte(code)); !slices.Equal(result, []string{"a/a.h", "b.h", "d"}) {
		t.Errorf("%q", result)
	}
}

func TestDistributionTarget(t *testing.T) {
	if result := DistributionTarget("Zope.Interface__x"); result != "python_zope-interface-x" {
		t.Error(result)
	}
	if !Distribution.MatchString("usr/lib/python3.13/site-packages/a_b-1.0.dist-info/METADATA") {
		t.Error("doesn't match")
	}
}
