//go:build linux

package sandbox

import (
	"os"
	"strings"
	"testing"
)

func TestRun(t *testing.T) {
	if !Available() {
		t.Skip("Namespaces are not available")
	}
	root := t.TempDir()
	binds := map[string]string{"/proc": "/proc", "/dev": "/dev"}
	for _, name := range []string{"/usr", "/bin", "/lib", "/lib64"} {
		if _, err := os.Stat(name); err == nil {
			binds[name] = name
		}
	}
	output, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	command := Command{Root: root, Binds: binds, Directory: "/", Environment: map[string]string{"A": "b", "PATH": "/usr/bin:/bin"}, Output: output}
	command.Arguments = []string{"/bin/sh", "-e", "-c", "echo $A; id -u; uname -n; pwd; ls /proc/self/fd | wc -l; echo x > file; chown 5:5 file; stat -c %u file"}
	if err := Run(command); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(output.Name())
	// The shell passes three descriptors on, and ls opens a directory.
	if got := string(data); got != "b\n0\nlocalhost\n/\n4\n0\n" {
		t.Errorf("got %q", got)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 1 {
		t.Errorf("mount points remain: %v", entries)
	}

	command.Arguments = []string{"/bin/sh", "-c", "exit 3"}
	if err := Run(command); err == nil || !strings.Contains(err.Error(), "code 3:\nexit 3") {
		t.Errorf("got %v", err)
	}
	command.Arguments = []string{"/bin/sh", "-c", "kill -9 $$"}
	if err := Run(command); err == nil || !strings.Contains(err.Error(), "code -9") {
		t.Errorf("got %v", err)
	}
}

func TestRunNested(t *testing.T) {
	if !Available() {
		t.Skip("Namespaces are not available")
	}
	root := t.TempDir()
	binds, target := map[string]string{}, "/mnt"
	for _, name := range []string{"/usr", "/bin", "/lib", "/lib64"} {
		if _, err := os.Stat(name); err == nil {
			binds[name] = name
		}
	}
	if err := os.MkdirAll(root+"/mnt/x/x/x/x", 0o755); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		source := t.TempDir()
		if err := os.Mkdir(source+"/x", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source+"/file", nil, 0o644); err != nil {
			t.Fatal(err)
		}
		binds[source] = target
		target += "/x"
	}
	command := Command{Root: root, Binds: binds, Directory: "/mnt/x/x/x/x", Environment: map[string]string{"PATH": "/usr/bin:/bin"}, Output: os.Stderr}
	command.Arguments = []string{"/bin/sh", "-e", "-c", "for d in . .. ../.. ../../.. ../../../..; do test -e $d/file; done"}
	if err := Run(command); err != nil {
		t.Fatal(err)
	}
}
