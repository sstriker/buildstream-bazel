package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func digestOf(content string) string {
	hash := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(hash[:])
}

// serve is a registry that wants a token for all content.
func serve(t *testing.T, content map[string]string) *fetcher {
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("scope") != "repository:group/image:pull" || r.FormValue("service") != "registry" {
			t.Errorf("unexpected request for a token: %s", r.URL)
		}
		fmt.Fprint(w, `{"token": "secret"}`)
	})
	mux.HandleFunc("/v2/group/image/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="`+server.URL+`/token",service="registry",scope="ignored"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, ok := content[r.URL.Path[len("/v2/group/image/"):]]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, body)
	})
	return &fetcher{client: server.Client(), registry: server.URL, image: "group/image"}
}

func TestFetchImage(t *testing.T) {
	manifest := `{"layers": [{"digest": "` + digestOf("first") + `"}, {"digest": "` + digestOf("second") + `"}]}`
	f := serve(t, map[string]string{
		"manifests/" + digestOf(manifest): manifest,
		"blobs/" + digestOf("first"):      "first",
		"blobs/" + digestOf("second"):     "second",
	})
	output := t.TempDir() + "/image"
	if err := f.fetchImage(digestOf(manifest), output); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"manifest.json": manifest, "0": "first", "1": "second"} {
		if got, err := os.ReadFile(output + "/" + name); err != nil || string(got) != want {
			t.Errorf("%s is %q instead of %q (%v)", name, got, want, err)
		}
	}
}

func TestFetchImageChecksDigest(t *testing.T) {
	defer func(former []time.Duration) { delays = former }(delays)
	delays = nil
	f := serve(t, map[string]string{"manifests/" + digestOf("expected"): "other"})
	if err := f.fetchImage(digestOf("expected"), t.TempDir()); err == nil {
		t.Error("content with another digest was accepted")
	}
}
