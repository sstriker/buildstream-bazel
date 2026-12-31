package program

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestWriteEnd(t *testing.T) {
	file, err := os.Create(t.TempDir() + "/log")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	filler := strings.Repeat("checking for something... yes\n", 20000)
	start := "tool: no idea\nmake[1]: *** [Makefile:2: b.o] Error 1\nmake[1]: *** Waiting for unfinished jobs....\n" +
		strings.Repeat("make: *** No rule to make target 'a.o'.\n", 2)
	if _, err := file.WriteString(start + filler + "end\n"); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writeEnd(&output, file); err != nil {
		t.Fatal(err)
	}
	got := output.String()
	if !strings.HasPrefix(got, "tool: no idea\nmake[1]: *** [Makefile:2: b.o] Error 1\nmake: *** No rule to make target 'a.o'.\nOmitted the first ") {
		t.Errorf("starts with %q", got[:200])
	}
	if !strings.HasSuffix(got, "\nend\n") || strings.Contains(got, "Waiting") || len(got) > maximumOutput+200 {
		t.Errorf("got %d bytes", len(got))
	}
}
