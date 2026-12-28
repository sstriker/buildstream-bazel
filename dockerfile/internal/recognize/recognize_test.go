package recognize

import (
	"reflect"
	"testing"
	"testing/fstest"
)

func split(t *testing.T, r Recognizers, script string) []Part {
	t.Helper()
	parts, err := r.Split(script, "/src", []string{"PATH=/usr/bin", "V=13", "ARCH=amd64"})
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
		return Part{Kind: "apt", Script: script, Attributes: map[string]any{"packages": packages, "recommends": recommends, "upgrade": false}}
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
		"mkdir b && cd b && cmake .. && make install": {cmake(true, "mkdir b && cd /src/b && cmake .. && make install")},
		"apt-get install -y make && cd b && cmake ..": {
			apt(true, "apt-get install -y make", "make"),
			cmake(true, "cd /src/b && cmake .."),
		},
		"make -j4 install": {cmake(false, "make -j4 install")},
		// Not known in advance, or not a package of the distribution.
		"apt-get install -y $(cat list)": {{Script: "apt-get install -y $(cat list)"}},
		"apt-get install -y ./a.deb":     {{Script: "apt-get install -y ./a.deb"}},
		"apt-get install -y $HOSTNAME":   {{Script: "apt-get install -y $HOSTNAME"}},
		// What commands leave behind is known.
		"cd b && cmake .. && b/x": {
			cmake(true, "cd /src/b && cmake .."),
			{Script: "cd /src/b && b/x"},
		},
		"export A='b c' && apt-get install -y make && cd /b && cmake -DA=\"$A\" .": {
			apt(true, "export A='b c' && apt-get install -y make", "make"),
			cmake(true, "export A='b c' && cd /b && cmake -DA=\"$A\" ."),
		},
		"(cd b && cmake . && make) && ls": {
			cmake(true, "cd /src/b && cmake . && make"),
			{Script: "ls"},
		},
		"if [ \"$ARCH\" = arm64 ]; then exit 1; elif [ -n \"$ARCH\" ] || false; then cmake -B b; fi && cmake --build b": {
			cmake(true, "cmake -B b && cmake --build b"),
		},
		"set -ex; cmake -B b; test -f x && rm x; ls": {
			cmake(true, "set -ex && cmake -B b"),
			{Script: "set -ex && { test -f x && rm x; } && ls"},
		},
		"make ${GOALS} -j${N:-$(nproc)}": {cmake(false, "make ${GOALS} -j${N:-$(nproc)}")},
		// These could change anything.
		"umask 0 && cmake -B b":        {{Script: "umask 0 && cmake -B b"}},
		"export A=$(ls) && cmake -B b": {{Script: "export A=$(ls) && cmake -B b"}},
		"export A=$HOME && cmake -B b": {{Script: "export A=$HOME && cmake -B b"}},
		// Whether these run depends on others.
		"set -e; cmake -B b; ls && . x; ls": {{Script: "set -e; cmake -B b; ls && . x; ls"}},
		"if [ -f x ]; then cmake -B b; fi":  {{Script: "if [ -f x ]; then cmake -B b; fi"}},
		"cmake -B b; true":                  {{Script: "cmake -B b; true"}},
		"cmake -B b || true":                {{Script: "cmake -B b || true"}},
	} {
		if got := split(t, r, script); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %#v\nwant %#v", script, got, want)
		}
	}
}

func TestApt(t *testing.T) {
	r, err := Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	parts := split(t, r, "apt-get update && apt-get upgrade -yq && apt install -qqy curl=8.5.0-2* && apt autoremove -y && apt clean")
	want := map[string]any{"packages": []string{"curl=8.5.0-2*"}, "recommends": true, "upgrade": true}
	if len(parts) != 1 || parts[0].Kind != "apt" || !reflect.DeepEqual(parts[0].Attributes, want) {
		t.Errorf("got %#v", parts)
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
	if _, err := r.Split("true", "/", nil); err == nil {
		t.Error("A recognizer can claim more commands than there are")
	}
}
