package introspect

import (
	"strings"
	"testing"
)

func TestShorten(t *testing.T) {
	if got := shorten("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	got := shorten("exit code 2:"+strings.Repeat("é", 1000)+"the end", 1000)
	if !strings.HasPrefix(got, "exit code 2:") || !strings.HasSuffix(got, "the end") || len(got) > 1010 || strings.ToValidUTF8(got, "?") != got {
		t.Errorf("got %q", got)
	}
}
