package pyjson

import (
	"os"
	"path/filepath"
	"testing"
)

// The output of Python for the same value.
const expected = "{\n\"a\": [],\n\"b\": {},\n\"links\": {\n\"caf\\udce9 \\u00e9 \\ud83d\\ude00 \\\"\\\\\\n\\u0001\\u007f</\": \"x\"\n},\n\"list\": [\n1,\n2.50,\ntrue,\nnull\n]\n}"

const name = "caf\xe9 é 😀 \"\\\n\x01\x7f</"

func TestRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.json")
	if err := os.WriteFile(path, []byte(expected), 0o644); err != nil {
		t.Fatal(err)
	}
	var value map[string]any
	if err := ReadFile(path, &value); err != nil {
		t.Fatal(err)
	}
	links := value["links"].(map[string]any)
	for key, target := range links {
		if Decode(key) != name {
			t.Errorf("got %q", Decode(key))
		}
		value["links"] = map[string]string{Decode(key): target.(string)}
	}
	data, err := Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != expected {
		t.Errorf("got %s", data)
	}
}

func TestEscapedBackslash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.json")
	if err := os.WriteFile(path, []byte(`["\\udce9"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	var value []string
	if err := ReadFile(path, &value); err != nil {
		t.Fatal(err)
	}
	if Decode(value[0]) != `\udce9` {
		t.Errorf("got %q", value[0])
	}
}
