package lock

import (
	"reflect"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	// Each is lower than the next one.
	versions := []string{
		"1.0~beta1", "1.0~rc1-1", "1.0", "1.0-0ubuntu1", "1.0-1", "1.0-1+b1", "1.0a", "1.0+dfsg", "1.2", "1.10",
		"2.39-0ubuntu8.5", "2.39-0ubuntu8.10", "1:0.5",
	}
	for i, a := range versions {
		for j, b := range versions {
			got := compareVersions(a, b)
			if i < j && got >= 0 || i == j && got != 0 || i > j && got <= 0 {
				t.Errorf("compareVersions(%s, %s) = %d", a, b, got)
			}
		}
	}
	if compareVersions("0:1.0", "1.0") != 0 || compareVersions("1.01", "1.1") != 0 {
		t.Error("Equal versions differ")
	}
}

const available = `Package: app
Architecture: amd64
Version: 2
Depends: libapp (= 2), virtual | real, libc (>= 2)
Recommends: docs

Package: libapp
Architecture: amd64
Version: 2
Pre-Depends: libc

Package: libapp
Architecture: amd64
Version: 1.5
Depends: libc (>= 2)

Package: libc
Architecture: amd64
Version: 2

Package: libc-tools
Architecture: amd64
Version: 2
Depends: libc (= 2)

Package: provider
Architecture: all
Version: 1
Provides: virtual

Package: real
Architecture: all
Version: 1

Package: docs
Architecture: all
Version: 1

Package: other
Architecture: arm64
Version: 1
`

const status = `Package: libc
Status: install ok installed
Architecture: amd64
Version: 1

Package: libc-tools
Status: install ok installed
Architecture: amd64
Version: 1
Depends: libc (= 1)

Package: provider
Status: deinstall ok config-files
Architecture: all
Version: 1
`

func TestResolve(t *testing.T) {
	index := &Index{available: map[string]*Package{}, versions: map[string][]*Package{}}
	if err := parsePackages(strings.NewReader(available), "amd64", "", index.add); err != nil {
		t.Fatal(err)
	}
	index.finish()
	installed := map[string]*Package{}
	if err := parsePackages(strings.NewReader(status), "amd64", "", func(p *Package) { installed[p.Name] = p }); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		requested  string
		recommends bool
		want       []string
	}{
		// libc needs to be replaced, and so does what depends on its version.
		{"app", false, []string{"app", "libapp", "libc", "libc-tools", "real"}},
		{"app", true, []string{"app", "docs", "libapp", "libc", "libc-tools", "real"}},
		{"libapp", false, []string{"libapp"}},
		{"virtual", false, []string{"provider"}},
		{"libapp=1.*", false, []string{"libapp", "libc", "libc-tools"}},
		// Without any names, this upgrades.
		{"", false, []string{"libc", "libc-tools"}},
	} {
		packages, err := index.Resolve(installed, Request{Names: strings.Fields(test.requested), Recommends: test.recommends, Upgrade: test.requested == ""})
		if err != nil {
			t.Error(err)
			continue
		}
		var got []string
		for _, p := range packages {
			got = append(got, p.Name)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %v, want %v", test.requested, got, test.want)
		}
	}
	if _, err := index.Resolve(installed, Request{Names: []string{"other"}}); err == nil {
		t.Error("A package for another architecture got selected")
	}
	if _, err := index.Resolve(installed, Request{Names: []string{"libapp=3"}}); err == nil {
		t.Error("A version that doesn't exist got selected")
	}
}
