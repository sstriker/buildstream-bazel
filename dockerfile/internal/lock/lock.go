// Package lock pins what a Dockerfile refers to by name: base images, and
// packages of the distribution.
package lock

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
)

// Lock is the content of a lock file.
type Lock struct {
	// Images are by reference without a digest, such as docker.io/library/ubuntu:24.04.
	Images map[string]*Image `json:"images"`
	// Packages are by the key that PackagesKey returns.
	Packages map[string]*Packages `json:"packages,omitempty"`
}

// Image is a base image.
type Image struct {
	Config   json.RawMessage `json:"config"`
	Digest   string          `json:"digest"`
	Layers   []Layer         `json:"layers"`
	Registry string          `json:"registry"`
	// Repository is relative to the registry.
	Repository string `json:"repository"`
	// Token is where to obtain access, as registries need that for public images too.
	Token string `json:"token,omitempty"`
}

// Layer is an archive of a base image.
type Layer struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size"`
}

// Packages are what a command installs.
type Packages struct {
	Files     []File   `json:"files"`
	Requested []string `json:"requested"`
	Snapshot  string   `json:"snapshot"`
}

// File is a package.
type File struct {
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

// Read returns an empty lock if the file doesn't exist.
func Read(path string) (*Lock, error) {
	result := &Lock{Images: map[string]*Image{}, Packages: map[string]*Packages{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return nil, err
	}
	return result, json.Unmarshal(data, result)
}

// Marshal returns the content of the lock file.
func (l *Lock) Marshal() ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", " ")
	err := encoder.Encode(l)
	return b.Bytes(), err
}
