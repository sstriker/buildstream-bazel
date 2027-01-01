package lower

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/converter/internal/ninja"
	"github.com/sstriker/buildstream-bazel/internal/shadow"
)

func TestRepeatedByBuild(t *testing.T) {
	graph := &ninja.Graph{
		Rules: map[string]*ninja.Rule{"CUSTOM_COMMAND": {
			Name:     "CUSTOM_COMMAND",
			Bindings: map[string]string{"command": "$COMMAND"},
		}},
		Builds: []*ninja.Build{{
			Rule:    "CUSTOM_COMMAND",
			Outputs: []string{"lib/split/a.stamp", "lib/split/a.0.cpp"},
			Bindings: map[string]string{
				"COMMAND": "cd /b/lib && /usr/bin/python3 /t/split.py -o /b/lib/split \"/s/a b.cpp\" && /usr/bin/other",
			},
		}},
	}
	commands := buildCommands(graph, "/b")

	split := []string{"/usr/bin/python3", "/t/split.py", "-o", "/b/lib/split", "/s/a b.cpp"}
	call := func(change func(*shadow.ExecuteProcessCall)) shadow.ExecuteProcessCall {
		c := shadow.ExecuteProcessCall{Commands: [][]string{split}, WorkingDirectory: "/b/lib"}
		if change != nil {
			change(&c)
		}
		return c
	}
	for name, test := range map[string]struct {
		call shadow.ExecuteProcessCall
		want bool
	}{
		"same": {call(nil), true},
		"later command": {call(func(c *shadow.ExecuteProcessCall) {
			c.Commands = [][]string{{"/usr/bin/other"}}
		}), true},
		"other arguments": {call(func(c *shadow.ExecuteProcessCall) {
			c.Commands = [][]string{split[:4]}
		}), false},
		"other directory": {call(func(c *shadow.ExecuteProcessCall) {
			c.WorkingDirectory = "/b"
		}), false},
		"unknown directory": {call(func(c *shadow.ExecuteProcessCall) {
			c.WorkingDirectory = ""
		}), false},
		"output is used": {call(func(c *shadow.ExecuteProcessCall) {
			c.OutputVariable = "files"
		}), false},
		"pipe": {call(func(c *shadow.ExecuteProcessCall) {
			c.Commands = append(c.Commands, []string{"sort"})
		}), false},
	} {
		if got := repeatedByBuild(test.call, commands); got != test.want {
			t.Errorf("%s: got %v, want %v", name, got, test.want)
		}
	}
}
