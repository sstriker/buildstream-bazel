package main

import "testing"

func TestLinkableRepeatedly(t *testing.T) {
	plain := "cc_library(\n    name = \"a\",\n    copts = [\n        \"-O2\",\n    ],\n)\n"
	tagged := "\ncc_library(\n    name = \"b\",\n    tags = [\"manual\"],\n)\n"
	want := "cc_library(\n    name = \"a\",\n    copts = [\n        \"-O2\",\n    ],\n    tags = [\"LINKABLE_MORE_THAN_ONCE\"],\n)\n" + tagged
	if got := linkableRepeatedly(plain + tagged); got != want {
		t.Errorf("got %s", got)
	}
	shared := plain + "\ncc_shared_library(\n    name = \"a_shared\",\n)\n"
	if got := linkableRepeatedly(shared); got != shared {
		t.Errorf("got %s", got)
	}
}
