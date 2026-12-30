package recognize

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const schema = `<schemalist><schema id="a.%" path="/a/%/"><key name="k" type="b"><default>true</default></key></schema></schemalist>
`

var mimeInfo = `<?xml version="1.0"?>
<mime-info xmlns="http://www.freedesktop.org/standards/shared-mime-info">
<mime-type type="x-a/one"><comment>x</comment><glob pattern="*.one"/><magic><match value="ab" type="string" offset="0"/></magic></mime-type>
<mime-type
 type="x-a/two"><comment>x</comment><glob pattern="*.two"/></mime-type>
</mime-info>
`

const p11Kit = "/usr/lib/x/pkgconfig/p11-kit-1.pc"

// TestIntegrate checks what recognizers tell, by running the programs where possible.
func TestIntegrate(t *testing.T) {
	trust := map[string]string{p11Kit: "prefix=/usr\np11_trust_paths=/a:/b\n"}
	trustPaths := []string{"/a", "/a/**", "/b", "/b/**"}
	fonts := map[string]string{
		"/etc/fonts/fonts.conf": "<dir>/usr/share/fonts</dir>\n<dir prefix=\"xdg\">fonts</dir><dir>~/.fonts</dir>\n<cachedir>/var/cache/f</cachedir><cachedir>~/.f</cachedir>",
	}
	for _, test := range []struct {
		command string
		files   map[string]string
		// want is nil if the program has to run.
		want *Creates
		// runs is whether the test runs the program, if installed.
		runs bool
	}{
		{
			command: "glib-compile-schemas s",
			files: map[string]string{
				"s/a.one.gschema.xml": strings.ReplaceAll(schema, "%", "one"), "s/a.two.gschema.xml": strings.ReplaceAll(schema, "%", "two"),
				"s/z.gschema.override": "[a.one]\nk=false\n", "s/other.xml": "x", "s/sub/a.gschema.xml": "x",
			},
			want: &Creates{Files: []string{"s/gschemas.compiled"}, Reads: []string{"s/*.enums.xml", "s/*.gschema.override", "s/*.gschema.xml"}},
			runs: true,
		},
		{
			command: "glib-compile-schemas --strict --targetdir=out s",
			files:   map[string]string{"s/a.gschema.xml": strings.ReplaceAll(schema, "%", "one"), "out/x": ""},
			want:    &Creates{Files: []string{"out/gschemas.compiled"}, Reads: []string{"s/*.enums.xml", "s/*.gschema.override", "s/*.gschema.xml"}},
			runs:    true,
		},
		{command: "glib-compile-schemas s", files: map[string]string{"s/gschemas.compiled": "x"}},
		{command: "glib-compile-schemas --dry-run s", files: map[string]string{"s/a.gschema.xml": "x"}},
		{
			command: "gio-querymodules m",
			files:   map[string]string{"m/liba.so": "", "m/b.txt": ""},
			want:    &Creates{Files: []string{"m/giomodule.cache"}, Reads: []string{"m/lib*.so"}, Loads: []string{"m/lib*.so"}},
		},
		{command: "gio-querymodules m", files: map[string]string{"m/b.so": ""}},
		{
			command: "update-mime-database m",
			files:   map[string]string{"m/packages/a.xml": mimeInfo, "m/packages/unrelated": "x"},
			want: &Creates{Files: []string{
				"m/XMLnamespaces", "m/aliases", "m/generic-icons", "m/globs", "m/globs2", "m/icons", "m/magic", "m/mime.cache",
				"m/subclasses", "m/treemagic", "m/types", "m/version", "m/x-a/one.xml", "m/x-a/two.xml",
			}, Reads: []string{"m/packages/*.xml"}},
			runs: true,
		},
		{command: "update-mime-database -n m", files: map[string]string{"m/packages/a.xml": mimeInfo}},
		{command: "update-mime-database m", files: map[string]string{"m/x": ""}},
		{
			command: "gtk-update-icon-cache i",
			files: map[string]string{
				"i/index.theme": "[Icon Theme]\nName=x\nDirectories=16x16/apps\n[16x16/apps]\nSize=16\n", "i/16x16/apps/a.png": "x",
			},
			want: &Creates{Files: []string{"i/icon-theme.cache"}, Reads: []string{"i/**"}},
			runs: true,
		},
		{command: "gtk-update-icon-cache i", files: map[string]string{"i/16x16/apps/a.png": "x"}},
		{command: "gtk-update-icon-cache --validate i", files: map[string]string{"i/index.theme": "x"}},
		{
			command: "gtk-query-immodules-3.0 --update-cache",
			files:   map[string]string{"/usr/lib/x/gtk-3.0/3.0.0/immodules/im-a.so": ""},
			want: &Creates{
				Files: []string{"/usr/lib/x/gtk-3.0/3.0.0/immodules.cache"},
				Reads: []string{"/usr/lib/x/gtk-3.0/3.0.0/immodules/*.so"},
				Loads: []string{"/usr/lib/x/gtk-3.0/3.0.0/immodules/*.so"},
			},
		},
		{command: "gtk-query-immodules-3.0", files: map[string]string{"/usr/lib/x/gtk-3.0/3.0.0/immodules/im-a.so": ""}},
		{command: "gtk-query-immodules-3.0 --update-cache"},
		{
			command: "update-desktop-database",
			files:   map[string]string{"/usr/share/applications/a.desktop": ""},
			want: &Creates{
				Files: []string{"/usr/share/applications/mimeinfo.cache"},
				Reads: []string{"/usr/local/share/applications/**/*.desktop", "/usr/share/applications/**/*.desktop"},
			},
		},
		{
			command: "update-desktop-database -q d",
			files:   map[string]string{"d/a.desktop": "[Desktop Entry]\nType=Application\nName=x\nExec=x\nMimeType=x-a/one;\n", "d/x": ""},
			want:    &Creates{Files: []string{"d/mimeinfo.cache"}, Reads: []string{"d/**/*.desktop"}},
			runs:    true,
		},
		{
			command: "fc-cache -rs", files: fonts,
			want: &Creates{Directories: []string{"/var/cache/f"}, Reads: []string{"/etc/fonts/**", "/usr/share/fonts/**"}},
		},
		{command: "fc-cache -r", files: fonts},
		{command: "fc-cache -rs"},
		{
			command: "trust extract --format=pem-bundle --filter=ca-anchors --overwrite --comment --purpose server-auth /x/y.pem", files: trust,
			want: &Creates{Files: []string{"/x/y.pem"}, Reads: trustPaths},
		},
		{
			command: "p11-kit extract --format=pem-directory-hash --filter=ca-anchors --overwrite /x", files: trust,
			want: &Creates{Directories: []string{"/x"}, Reads: trustPaths},
		},
		{command: "trust extract --format=pem-bundle /x/y.pem"},
		{command: "trust list", files: trust},
		{
			command: "create-cracklib-dict -o /x/d words", files: map[string]string{"words": "x"},
			want: &Creates{Files: []string{"/x/d.hwm", "/x/d.pwd", "/x/d.pwi"}, Reads: []string{"words"}},
		},
		{
			command: "xmlcatalog --noout --create c",
			want:    &Creates{Files: []string{"c"}, Reads: []string{"c"}},
			runs:    true,
		},
		{
			command: "xmlcatalog --noout --add delegatePublic x file:///y c",
			files:   map[string]string{"c": "<?xml version=\"1.0\"?>\n<catalog xmlns=\"urn:oasis:names:tc:entity:xmlns:xml:catalog\"/>\n"},
			want:    &Creates{Files: []string{"c"}, Reads: []string{"c"}},
			runs:    true,
		},
		{command: "xmlcatalog --create c"},
		{command: "xmlcatalog --noout c x"},
		{
			command: "install-info --info-dir=i i/a.info",
			files:   map[string]string{"i/a.info": "INFO-DIR-SECTION A\nSTART-INFO-DIR-ENTRY\n* a: (a). x\nEND-INFO-DIR-ENTRY\n"},
			want:    &Creates{Files: []string{"i/dir"}, Reads: []string{"i/dir", "i/a.info"}},
			runs:    true,
		},
		{command: "install-info --delete --info-dir=i i/a.info", files: map[string]string{"i/a.info": ""}},
		{command: "install-info --info-dir=i i/a.info"},
		{
			command: "ldconfig",
			files: map[string]string{
				"/etc/ld.so.conf": "include ld.so.conf.d/*.conf\n/a # b\n", "/etc/ld.so.conf.d/x.conf": "/x/\nhwcap 1 y\n",
			},
			want: &Creates{Files: []string{"/etc/ld.so.cache"}, Reads: []string{
				"/etc/ld.so.conf", "/etc/ld.so.conf.d/*.conf",
				"/a/*.so*", "/a/glibc-hwcaps/**", "/lib/*.so*", "/lib/glibc-hwcaps/**", "/lib64/*.so*", "/lib64/glibc-hwcaps/**",
				"/usr/lib/*.so*", "/usr/lib/glibc-hwcaps/**", "/usr/lib64/*.so*", "/usr/lib64/glibc-hwcaps/**", "/x/*.so*", "/x/glibc-hwcaps/**",
			}},
		},
		{
			// Debian and freedesktop-sdk have a directory for each architecture.
			command: "ldconfig",
			files:   map[string]string{"/usr/lib/x86_64-linux-gnu/libc.so.6": ""},
			want: &Creates{Files: []string{"/etc/ld.so.cache"}, Reads: []string{
				"/etc/ld.so.conf", "/lib/*.so*", "/lib/glibc-hwcaps/**", "/lib64/*.so*", "/lib64/glibc-hwcaps/**",
				"/usr/lib/*.so*", "/usr/lib/glibc-hwcaps/**", "/usr/lib/x86_64-linux-gnu/*.so*",
				"/usr/lib/x86_64-linux-gnu/glibc-hwcaps/**", "/usr/lib64/*.so*", "/usr/lib64/glibc-hwcaps/**",
			}},
		},
		{command: "ldconfig -r x"},
		{command: "ldconfig", files: map[string]string{"/etc/ld.so.conf": "include /etc/ld.so.conf"}},
	} {
		t.Run(test.command, func(t *testing.T) {
			t.Parallel()
			argv := strings.Fields(test.command)
			got, err := Integrate(Integration{
				Driver: argv[0], Args: argv[1:],
				Contents: func(path string) (string, error) {
					if body, ok := test.files[path]; ok {
						return body, nil
					}
					return "", os.ErrNotExist
				},
				Glob: func(pattern string) ([]string, error) {
					var result []string
					for path := range test.files {
						for ; path != "." && path != "/"; path = filepath.Dir(path) {
							if ok, _ := filepath.Match(pattern, path); ok {
								result = append(result, path)
							}
						}
					}
					slices.Sort(result)
					return slices.Compact(result), nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (test.want == nil) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
			if got == nil {
				return
			}
			a, b := got.Absolute("/cwd"), test.want.Absolute("/cwd")
			if !slices.Equal(a.Files, b.Files) || !slices.Equal(a.Directories, b.Directories) || !slices.Equal(a.Reads, b.Reads) || !slices.Equal(a.Loads, b.Loads) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
			if !test.runs {
				return
			}
			if _, err := exec.LookPath(argv[0]); err != nil {
				t.Skipf("%s is not installed", argv[0])
			}
			all := runIntegration(t, argv, test.files)
			if written := slices.Sorted(maps.Keys(all)); !slices.Equal(written, slices.Sorted(slices.Values(got.Files))) {
				t.Errorf("recognizer has %q, but the program wrote %q", got.Files, written)
			}
			// The rest shouldn't matter.
			needed := map[string]string{}
			for path, body := range test.files {
				if slices.ContainsFunc(got.Reads, func(pattern string) bool { return matches(pattern, path) }) {
					needed[path] = body
				}
			}
			if !maps.Equal(all, runIntegration(t, argv, needed)) {
				t.Errorf("the output differs if there is nothing but %q", got.Reads)
			}
		})
	}
}

func matches(pattern, path string) bool {
	expression := regexp.QuoteMeta(pattern)
	for _, r := range [][2]string{{`\*\*/`, `(?:.*/)?`}, {`\*\*`, `.*`}, {`\*`, `[^/]*`}} {
		expression = strings.ReplaceAll(expression, r[0], strings.ReplaceAll(r[1], "*", "\x00"))
	}
	return regexp.MustCompile("^" + strings.ReplaceAll(expression, "\x00", "*") + "$").MatchString(path)
}

// runIntegration returns the files that a program creates or changes.
func runIntegration(t *testing.T, argv []string, files map[string]string) map[string]string {
	// Some of them write the path.
	directory := filepath.Join(t.TempDir(), "x")
	for path, body := range files {
		full := filepath.Join(directory, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"", "out"} {
		if err := os.MkdirAll(filepath.Join(directory, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = directory
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	result := map[string]string{}
	err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		relative, _ := filepath.Rel(directory, path)
		body, err := os.ReadFile(path)
		if before, ok := files[relative]; !ok || before != string(body) {
			result[relative] = string(body)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// TestIntegrationTools checks that all files compile, and have the function.
func TestIntegrationTools(t *testing.T) {
	for tool := range IntegrationTools() {
		if _, err := Integrate(Integration{
			Driver:   tool,
			Contents: func(string) (string, error) { return "", os.ErrNotExist },
			Glob:     func(string) ([]string, error) { return nil, nil },
		}); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}
