package dryrun

import "testing"

func TestUseProcessors(t *testing.T) {
	for flags, want := range map[string]string{
		"-j4": "-j16", "-k -j4 V=1": "-k -j16 V=1", "-j1": "-j1", "": "", "-j40": "-j16", "X=-j4": "X=-j4",
	} {
		environment := map[string]string{"MAKEFLAGS": flags}
		useProcessors(environment, 16)
		if got := environment["MAKEFLAGS"]; got != want {
			t.Errorf("%q: got %q, want %q", flags, got, want)
		}
	}
}
