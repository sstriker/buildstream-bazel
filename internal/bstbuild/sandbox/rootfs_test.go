package sandbox

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// The root of this computer can be that of the sandbox as well.
func TestRunInRootfs(t *testing.T) {
	if !Available() {
		t.Skip("needs namespaces")
	}
	source, temporary := t.TempDir(), t.TempDir()
	if err := os.WriteFile(source+"/file", []byte("content"), 0o644); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	c := Command{
		Binds: map[string]string{
			source:           source, // This is below /tmp, unlike TMPDIR.
			source + "/file": "/etc/added.d/file",
			temporary:        "/usr/local/added",
		},
		Directory: source, Environment: map[string]string{"PATH": "/usr/bin:/bin"}, Output: &output,
		Arguments: []string{"sh", "-c", "cat /etc/added.d/file file; ls -d /etc/added.d /usr/local/added /usr/bin/env; touch new /tmp/temporary; exit 3"},
	}
	other := t.TempDir()
	err := RunInRootfs("/", other, c)
	if exit, ok := err.(*ExitError); !ok || exit.Code != 3 {
		t.Errorf("got %v, want exit code 3: %s", err, output.String())
	}
	if got := output.String(); !strings.HasPrefix(got, "contentcontent/etc/added.d\n/usr/bin/env\n/usr/local/added\n") {
		t.Errorf("got %q", got)
	}
	for _, name := range []string{source + "/new", other + "/temporary"} {
		if _, err := os.Stat(name); err != nil {
			t.Error(err)
		}
	}
	for _, name := range []string{"/etc/added.d", "/usr/local/added"} {
		if _, err := os.Stat(name); err == nil {
			t.Errorf("%s exists outside of the sandbox", name)
		}
	}
}
