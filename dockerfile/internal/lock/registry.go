package lock

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/buildkit/client/llb/sourceresolver"
	digest "github.com/opencontainers/go-digest"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"
)

// Resolver provides the configuration of images to BuildKit, from the lock.
type Resolver struct {
	Lock     *Lock
	Platform ocispecs.Platform
	// Update is whether to look up images that the lock doesn't have.
	Update bool

	mutex sync.Mutex
	used  map[string]bool
}

var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// ResolveImageConfig implements llb.ImageMetaResolver. BuildKit calls it for
// several stages at a time, which can have the same image.
func (r *Resolver) ResolveImageConfig(ctx context.Context, ref string, _ sourceresolver.Opt) (string, digest.Digest, []byte, error) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", "", nil, err
	}
	named = reference.TagNameOnly(named)
	key := named.String()
	r.mutex.Lock()
	defer r.mutex.Unlock()
	image := r.Lock.Images[key]
	if image == nil {
		if !r.Update {
			return "", "", nil, fmt.Errorf("the lock file doesn't have %s: use --update-lock", key)
		}
		if image, err = fetchImage(ctx, named, r.Platform); err != nil {
			return "", "", nil, fmt.Errorf("%s: %w", key, err)
		}
		r.Lock.Images[key] = image
	}
	if r.used == nil {
		r.used = map[string]bool{}
	}
	r.used[key] = true
	return key, digest.Digest(image.Digest), image.Config, nil
}

// Prune removes images that weren't used.
func (r *Resolver) Prune() {
	for key := range r.Lock.Images {
		if !r.used[key] {
			delete(r.Lock.Images, key)
		}
	}
}

type client struct {
	registry   string
	repository string
	token      string
	tokenURL   string
}

func newClient(named reference.Named) *client {
	domain := reference.Domain(named)
	if domain == "docker.io" {
		domain = "registry-1.docker.io"
	}
	return &client{registry: "https://" + domain, repository: reference.Path(named)}
}

func (c *client) get(ctx context.Context, path string, accept ...string) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.registry+"/v2/"+c.repository+"/"+path, nil)
		if err != nil {
			return nil, err
		}
		for _, a := range accept {
			request.Header.Add("Accept", a)
		}
		if c.token != "" {
			request.Header.Set("Authorization", "Bearer "+c.token)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return nil, err
		}
		if response.StatusCode == http.StatusOK {
			return response, nil
		}
		challenge := response.Header.Get("WWW-Authenticate")
		_ = response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized || attempt > 0 {
			return nil, fmt.Errorf("%s: %s", request.URL, response.Status)
		}
		if err := c.authorize(ctx, challenge); err != nil {
			return nil, err
		}
	}
}

var parameter = regexp.MustCompile(`(\w+)="([^"]*)"`)

// authorize obtains a token from where the registry says to.
func (c *client) authorize(ctx context.Context, challenge string) error {
	fields := map[string]string{}
	for _, m := range parameter.FindAllStringSubmatch(challenge, -1) {
		fields[m[1]] = m[2]
	}
	if !strings.HasPrefix(challenge, "Bearer ") || !strings.HasPrefix(fields["realm"], "https://") {
		return fmt.Errorf("%s needs credentials, which are not supported yet", c.registry)
	}
	c.tokenURL = fields["realm"] + "?" + url.Values{
		"service": {fields["service"]},
		"scope":   {"repository:" + c.repository + ":pull"},
	}.Encode()
	data, err := fetch(ctx, c.tokenURL)
	if err != nil {
		return err
	}
	var response struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	c.token = response.Token
	if c.token == "" {
		c.token = response.AccessToken
	}
	return nil
}

// Transfers sometimes stall, which nothing else notices.
const (
	fetchAttempts = 4
	fetchTimeout  = 45 * time.Second
)

func fetch(ctx context.Context, address string) ([]byte, error) {
	var data []byte
	var err error
	for range fetchAttempts {
		var retry bool
		if data, retry, err = fetchOnce(ctx, address); err == nil || !retry {
			break
		}
	}
	return data, err
}

// fetchOnce also returns whether trying again makes sense.
func fetchOnce(ctx context.Context, address string) ([]byte, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, true, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, response.StatusCode >= http.StatusInternalServerError, fmt.Errorf("%s: %s", address, response.Status)
	}
	data, err := io.ReadAll(response.Body)
	return data, true, err
}

// blob returns content after checking its digest.
func (c *client) blob(ctx context.Context, path string, d digest.Digest, accept ...string) ([]byte, digest.Digest, error) {
	response, err := c.get(ctx, path, accept...)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, "", err
	}
	actual := digest.FromBytes(data)
	if d != "" && actual != d {
		return nil, "", fmt.Errorf("%s has digest %s instead of %s", path, actual, d)
	}
	return data, actual, nil
}

func fetchImage(ctx context.Context, named reference.Named, platform ocispecs.Platform) (*Image, error) {
	c := newClient(named)
	version, expected := "latest", digest.Digest("")
	if t, ok := named.(reference.Tagged); ok {
		version = t.Tag()
	}
	if d, ok := named.(reference.Digested); ok {
		expected = d.Digest()
		version = expected.String()
	}
	data, d, err := c.blob(ctx, "manifests/"+version, expected, manifestTypes...)
	if err != nil {
		return nil, err
	}
	var manifest struct {
		ocispecs.Manifest
		Manifests []ocispecs.Descriptor `json:"manifests"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	result := &Image{Digest: d.String(), Registry: c.registry, Repository: c.repository}
	if len(manifest.Manifests) > 0 {
		found := digest.Digest("")
		for _, m := range manifest.Manifests {
			if p := m.Platform; found == "" && p != nil && p.OS == platform.OS && p.Architecture == platform.Architecture && (platform.Variant == "" || p.Variant == platform.Variant) {
				found = m.Digest
			}
		}
		if found == "" {
			return nil, fmt.Errorf("there is no image for %s/%s", platform.OS, platform.Architecture)
		}
		if data, _, err = c.blob(ctx, "manifests/"+found.String(), found, manifestTypes...); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &manifest.Manifest); err != nil {
			return nil, err
		}
	}
	if data, _, err = c.blob(ctx, "blobs/"+manifest.Config.Digest.String(), manifest.Config.Digest); err != nil {
		return nil, err
	}
	result.Config = data
	result.Token = c.tokenURL
	for _, l := range manifest.Layers {
		result.Layers = append(result.Layers, Layer{Digest: l.Digest.String(), Size: l.Size})
	}
	return result, nil
}

// readLayer calls a function with a layer of an image.
func (i *Image) readLayer(ctx context.Context, layer Layer, f func(io.Reader) error) error {
	c := &client{registry: i.Registry, repository: i.Repository}
	response, err := c.get(ctx, "blobs/"+layer.Digest)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	verifier := digest.Digest(layer.Digest).Verifier()
	if err := f(io.TeeReader(response.Body, verifier)); err != nil {
		return err
	}
	if _, err := io.Copy(verifier, response.Body); err != nil {
		return err
	}
	if !verifier.Verified() {
		return fmt.Errorf("layer %s has another digest", layer.Digest)
	}
	return nil
}
