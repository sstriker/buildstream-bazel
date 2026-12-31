package main

import (
	"slices"
	"strings"
	"testing"
)

func TestSetAside(t *testing.T) {
	c := &conversion{artifact: &installation{}, notInstalled: map[string]bool{}, converted: []string{"lib", "prog", "renamed", "check", "tool", "unit", "//sub:helper"}}
	rule := func(kind, name, more string) string {
		return kind + "(\n    name = \"" + name + "\",\n    srcs = [\"a.c\"],\n" + more + ")\n"
	}
	text := rule("cc_library", "lib", "") + rule("cc_binary", "prog", "") + rule("cc_binary", "renamed", "") +
		rule("cc_binary", "check", "    tags = [\"x\"],\n") + rule("cc_binary", "tool", "") + rule("cc_test", "unit", "")
	// Without knowing what builds the artifact, only tests are certain.
	c.artifact.placeholders = map[string]string{"usr/bin/prog": "program", "usr/bin/other": "program", "usr/bin/tool": "program"}
	if got := c.setAside(".", text); got != text {
		t.Errorf("got %s", got)
	}
	c.artifact.targets = map[string]string{"usr/bin/prog": "//:prog", "usr/bin/other": "//:renamed"}
	want := strings.Replace(text, `tags = ["x"]`, `tags = ["manual", "x"]`, 1)
	if got := c.setAside(".", text); got != want {
		t.Errorf("got %s", got)
	}
	if got := c.setAside("sub", rule("cc_binary", "helper", "")); got != rule("cc_binary", "helper", "    tags = [\"manual\"],\n") {
		t.Errorf("got %s", got)
	}
	// Meson tells which ones it doesn't install.
	other := &conversion{artifact: &installation{}, notInstalled: map[string]bool{"//:check": true}}
	if got := other.setAside(".", text); got != want {
		t.Errorf("got %s", got)
	}
	if got := c.defaultTargets(); !slices.Equal(got, []string{":lib", ":prog", ":renamed", ":tool"}) {
		t.Errorf("got %v", got)
	}
}
