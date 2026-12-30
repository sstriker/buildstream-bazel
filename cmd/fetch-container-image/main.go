// fetch-container-image downloads a container image from a registry:
//
//	fetch-container-image <registry URL> <image> <digest> <output directory>
//
// The output has manifest.json, and the layers as 0, 1, etc. Registries want a
// token, also for public images. This is only needed for as long as Bonanza's
// fetcher can't obtain these: see bonanza/freedesktop_sdk/sources.bzl.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// How long to wait before trying again if the network is flaky.
var delays = []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute}

type fetcher struct {
	client   *http.Client
	registry string
	image    string
	token    string
}

func main() {
	if len(os.Args) != 5 {
		fmt.Fprintf(os.Stderr, "usage: %s <registry URL> <image> <digest> <output directory>\n", os.Args[0])
		os.Exit(2)
	}
	f := &fetcher{client: &http.Client{Timeout: 30 * time.Minute}, registry: os.Args[1], image: os.Args[2]}
	if err := f.fetchImage(os.Args[3], os.Args[4]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func (f *fetcher) fetchImage(digest, output string) error {
	if err := os.MkdirAll(output, 0o755); err != nil {
		return err
	}
	name := output + "/manifest.json"
	if err := f.fetch("manifests/", digest, name); err != nil {
		return err
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	var manifest struct {
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	if len(manifest.Layers) == 0 {
		return fmt.Errorf("%s has no layers: it may be a list of images", digest)
	}
	for i, layer := range manifest.Layers {
		if err := f.fetch("blobs/", layer.Digest, output+"/"+strconv.Itoa(i)); err != nil {
			return err
		}
	}
	return nil
}

// fetch downloads what has a digest.
func (f *fetcher) fetch(kind, digest, output string) error {
	for i := 0; ; i++ {
		err := f.attempt(kind, digest, output)
		if err == nil || i == len(delays) {
			return err
		}
		fmt.Fprintln(os.Stderr, err)
		time.Sleep(delays[i])
	}
}

func (f *fetcher) attempt(kind, digest, output string) error {
	response, err := f.get(kind + digest)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	file, err := os.Create(output)
	if err != nil {
		return err
	}
	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, hash), response.Body)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if actual := "sha256:" + hex.EncodeToString(hash.Sum(nil)); actual != digest {
		return fmt.Errorf("%s has digest %s instead of %s", response.Request.URL, actual, digest)
	}
	return nil
}

// get responds to the registry telling where to obtain a token. These don't
// last long, so that may happen more than once.
func (f *fetcher) get(path string) (*http.Response, error) {
	for authorized := false; ; authorized = true {
		request, err := http.NewRequest(http.MethodGet, f.registry+"/v2/"+f.image+"/"+path, nil)
		if err != nil {
			return nil, err
		}
		request.Header.Add("Accept", "application/vnd.docker.distribution.manifest.v2+json")
		request.Header.Add("Accept", "application/vnd.oci.image.manifest.v1+json")
		if f.token != "" {
			// The client doesn't send it to other hosts that the server redirects to.
			request.Header.Set("Authorization", "Bearer "+f.token)
		}
		response, err := f.client.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode == http.StatusOK {
			return response, nil
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized || authorized {
			return nil, fmt.Errorf("%s: %s", request.URL, response.Status)
		}
		if err := f.authorize(response.Header.Get("WWW-Authenticate")); err != nil {
			return nil, err
		}
	}
}

var parameter = regexp.MustCompile(`(\w+)="([^"]*)"`)

func (f *fetcher) authorize(challenge string) error {
	fields := map[string]string{}
	for _, m := range parameter.FindAllStringSubmatch(challenge, -1) {
		fields[m[1]] = m[2]
	}
	if !strings.HasPrefix(challenge, "Bearer ") || fields["realm"] == "" {
		return fmt.Errorf("%s needs credentials", f.registry)
	}
	address := fields["realm"] + "?" + url.Values{
		"service": {fields["service"]},
		"scope":   {"repository:" + f.image + ":pull"},
	}.Encode()
	response, err := f.client.Get(address)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", address, response.Status)
	}
	var answer struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		return err
	}
	f.token = answer.Token
	if f.token == "" {
		f.token = answer.AccessToken
	}
	if f.token == "" {
		return fmt.Errorf("%s did not provide a token", address)
	}
	return nil
}
