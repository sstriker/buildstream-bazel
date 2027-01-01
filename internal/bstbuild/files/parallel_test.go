package files

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestCopyTree(t *testing.T) {
	from, to := t.TempDir(), t.TempDir()+"/new"
	for i := range 200 {
		directory := fmt.Sprintf("%s/%d/sub", from, i%7)
		if err := errors.Join(os.MkdirAll(directory, 0o755), os.WriteFile(fmt.Sprintf("%s/%d", directory, i), []byte(fmt.Sprint(i)), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Symlink("absent", from+"/0/link"), os.Chmod(from+"/0/sub/0", 0o755), CopyTree(from, to), SetTimes(to)); err != nil {
		t.Fatal(err)
	}
	for i := range 200 {
		name := fmt.Sprintf("%s/%d/sub/%d", to, i%7, i)
		data, err := os.ReadFile(name)
		if err != nil || string(data) != fmt.Sprint(i) {
			t.Errorf("%s: got %q, %v", name, data, err)
		}
		info, err := os.Stat(name)
		if err != nil || !info.ModTime().Equal(SourceTime) || (info.Mode()&0o100 != 0) != (i == 0) {
			t.Errorf("%s: got %v, %v", name, info, err)
		}
	}
	if target, err := os.Readlink(to + "/0/link"); target != "absent" {
		t.Errorf("got %q, %v", target, err)
	}
	// The link is there already.
	if err := CopyTree(from, to); err == nil {
		t.Error("no error")
	}
}

func TestParallelErrors(t *testing.T) {
	first, last := errors.New("first"), errors.New("last")
	p := NewParallel()
	for range 100 {
		if p.Run(func() error { return first }) != nil {
			break
		}
	}
	if err := p.Wait(last); !errors.Is(err, first) {
		t.Errorf("got %v", err)
	}
	if err := NewParallel().Wait(last); err != last {
		t.Errorf("got %v", err)
	}
	if err := NewParallel().Wait(nil); err != nil {
		t.Errorf("got %v", err)
	}
}
