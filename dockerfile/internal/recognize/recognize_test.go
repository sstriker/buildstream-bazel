package recognize

import (
	"reflect"
	"testing"
	"testing/fstest"
)

func split(t *testing.T, r Recognizers, script string) []Part {
	t.Helper()
	parts, err := r.Split(script, []string{"PATH=/usr/bin", "V=13"})
	if err != nil {
		t.Fatal(err)
	}
	return parts
}

func TestSplit(t *testing.T) {
	r, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	apt := func(recommends bool, script string, packages ...string) Part {
		return Part{Kind: "apt", Script: script, Attributes: map[string]any{"packages": packages, "recommends": recommends}}
	}
	cmake := func(configures bool, script string) Part {
		return Part{Kind: "cmake", Script: script, Attributes: map[string]any{"configures": configures}}
	}
	for script, want := range map[string][]Part{
		"apt-get update && apt-get install -y --no-install-recommends g++-$V && rm -rf /var/lib/apt/lists/*": {
			apt(false, "apt-get update && apt-get install -y --no-install-recommends g++-$V && rm -rf /var/lib/apt/lists/*", "g++-13"),
		},
		"apt-get update && apt-get install -y git && echo done > /x": {
			apt(true, "apt-get update && apt-get install -y git", "git"),
			{Script: "echo done >/x"},
		},
		"cmake -B build": {cmake(true, "cmake -B build")},
		"echo a && mkdir b && cmake -B b && cmake --build b -j$(nproc) && cp b/x /x && b/x --test": {
			{Script: "echo a"},
			cmake(true, "mkdir b && cmake -B b && cmake --build b -j$(nproc) && cp b/x /x"),
			{Script: "b/x --test"},
		},
		"mkdir b && cd b && cmake .. && make install": {cmake(true, "mkdir b && cd b && cmake .. && make install")},
		"apt-get install -y make && cd b && cmake ..": {
			apt(true, "apt-get install -y make", "make"),
			cmake(true, "cd b && cmake .."),
		},
		"make -j4 install": {cmake(false, "make -j4 install")},
		// Not known in advance, or not a package of the distribution.
		"apt-get install -y $(cat list)": {{Script: "apt-get install -y $(cat list)"}},
		"apt-get install -y ./a.deb":     {{Script: "apt-get install -y ./a.deb"}},
		"apt-get install -y $UNKNOWN":    {{Script: "apt-get install -y $UNKNOWN"}},
		// Commands affect others.
		"cd b && cmake .. && b/x":      {{Script: "cd b && cmake .. && b/x"}},
		"export A=b && cmake -B b":     {{Script: "export A=b && cmake -B b"}},
		"cmake -B b; true":             {{Script: "cmake -B b; true"}},
		"cmake -B b || true":           {{Script: "cmake -B b || true"}},
		"if true; then cmake -B b; fi": {{Script: "if true; then cmake -B b; fi"}},
	} {
		if got := split(t, r, script); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %#v\nwant %#v", script, got, want)
		}
	}
}

func TestOverrides(t *testing.T) {
	r, err := Load(fstest.MapFS{"cmake.star": {Data: []byte("def recognize(commands):\n    return None\n")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := split(t, r, "cmake -B b"); len(got) != 1 || got[0].Kind != "" {
		t.Errorf("The replaced recognizer still applies: %#v", got)
	}
	for name, source := range map[string]string{
		"no function":  "x = 1\n",
		"syntax error": "def",
	} {
		if _, err := Load(fstest.MapFS{"x.star": {Data: []byte(source)}}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	r, err = Load(fstest.MapFS{"a.star": {Data: []byte("def recognize(commands):\n    return {'kind': 'x', 'commands': 9}\n")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Split("true", nil); err == nil {
		t.Error("A recognizer can claim more commands than there are")
	}
}
