package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// volatile files differ each time that packages get installed, and aren't of any use.
var volatile = regexp.MustCompile(`^(?:var/log/(?:dpkg\.log|alternatives\.log|bootstrap\.log|apt(?:/.*)?)` +
	`|var/cache/(?:ldconfig/aux-cache|apt/.*\.bin|debconf/.*-old)|var/lib/(?:dpkg|systemd)/.*-old|(?:.*/)?__pycache__(?:/.*)?)$`)

const packageDirectory = "/run/packages"

// runCommand is RUN, optionally with packages to install instead of downloading any.
func runCommand(o *options) error {
	if o.Packages != nil && len(*o.Packages) == 0 {
		// The image has these already.
		return writeLayer(o.Output, tree{})
	}
	return withTemporary(func(directory string) error {
		root := filepath.Join(directory, "image")
		if err := extract(o.Layers, root, false); err != nil {
			return err
		}
		s, binds := o.Step, map[string]string{}
		if o.Packages != nil {
			binds[packageDirectory] = filepath.Join(directory, "packages")
			if err := os.Mkdir(binds[packageDirectory], 0o755); err != nil {
				return err
			}
			for _, p := range *o.Packages {
				if err := copyFile(p, filepath.Join(binds[packageDirectory], filepath.Base(p)), 0o644); err != nil {
					return err
				}
			}
			s.Env = append(slices.Clone(s.Env), "DEBIAN_FRONTEND=noninteractive")
			s.Args = []string{"/bin/sh", "-c", "apt-get install -y -q --no-install-recommends --allow-downgrades" +
				" -o APT::Sandbox::User=root -o Dpkg::Use-Pty=0 " + packageDirectory + "/*.deb"}
		}
		m, err := newMachine(directory, []string{root}, binds, s.Temporary)
		if err != nil {
			return err
		}
		if err := m.run(s); err != nil {
			fmt.Fprintln(os.Stderr, "If this needs the network: only commands that a recognizer supports can install packages.")
			return err
		}
		t, err := readTree(o.Layers...)
		if err != nil {
			return err
		}
		by, err := parseOwner(s.User, t)
		if err != nil {
			return err
		}
		if by == nil {
			by = &owner{}
		}
		nodes, err := changes(m.Upper, *by, volatile.MatchString)
		if err != nil {
			return err
		}
		return writeLayer(o.Output, nodes)
	})
}

// writeRootFS creates a directory with an image that build systems can deal with.
//
// These can't refer to a directory with dangling links, and follow others. So
// this lists the links that don't exist, or that are to a directory that is seen
// otherwise, in a file instead.
func writeRootFS(o *options) error {
	root, err := filepath.Abs(o.Output)
	if err != nil {
		return err
	}
	if err := extract(o.Layers, root, true); err != nil {
		return err
	}
	links, resolved := map[string]string{}, map[string]string{}
	err = filepath.WalkDir(root, func(full string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink == 0 {
			return err
		}
		target, err := os.Readlink(full)
		if err != nil {
			return err
		}
		parent := filepath.Dir(full)
		actual, err := filepath.EvalSymlinks(full)
		if parent == root || err != nil || strings.HasPrefix(parent+"/", actual+"/") {
			links[strings.TrimPrefix(full, root+"/")] = target
			return nil
		}
		// Others can't depend on the ones that this removes.
		directory, err := filepath.EvalSymlinks(filepath.Dir(parent + "/" + target))
		if err != nil {
			return err
		}
		resolved[full], err = filepath.Rel(parent, filepath.Join(directory, filepath.Base(target)))
		return err
	})
	if err != nil {
		return err
	}
	for p := range links {
		if err := os.Remove(filepath.Join(root, p)); err != nil {
			return err
		}
	}
	for full, target := range resolved {
		if err := errors.Join(os.Remove(full), os.Symlink(target, full)); err != nil {
			return err
		}
	}
	return writeJSON(o.Links, links)
}

// descriptor refers to part of an image.
type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

func (d descriptor) path() string { return "blobs/" + strings.Replace(d.Digest, ":", "/", 1) }

func digestOf(r io.Reader) (string, int64, error) {
	h := sha256.New()
	size, err := io.Copy(h, r)
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), size, err
}

// describeLayer also returns the digest of what the layer has without compression.
func describeLayer(archive string) (descriptor, string, error) {
	f, err := os.Open(archive)
	if err != nil {
		return descriptor{}, "", err
	}
	defer f.Close()
	digest, size, err := digestOf(f)
	if err != nil {
		return descriptor{}, "", err
	}
	d := descriptor{MediaType: "application/vnd.oci.image.layer.v1.tar", Digest: digest, Size: size}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return d, "", err
	}
	if magic, _ := bufio.NewReaderSize(io.NewSectionReader(f, 0, 2), 16).Peek(2); !bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		return d, digest, nil
	}
	d.MediaType += "+gzip"
	r, err := decompress(archive, f)
	if err != nil {
		return d, "", err
	}
	digest, _, err = digestOf(r)
	return d, digest, err
}

// writeImage creates an archive in the format of the OCI, that docker load
// accepts as well.
func writeImage(o *options) error {
	config := map[string]json.RawMessage{}
	if err := readJSON(o.Config, &config); err != nil {
		return err
	}
	var rootFS struct {
		Type    string   `json:"type"`
		DiffIDs []string `json:"diff_ids"`
	}
	if err := json.Unmarshal(config["rootfs"], &rootFS); err != nil {
		return err
	}
	var layers []descriptor
	var differences, paths []string
	files := map[string]string{}
	for _, l := range o.Layers {
		d, difference, err := describeLayer(l.Archive)
		if err != nil {
			return err
		}
		layers, differences, paths = append(layers, d), append(differences, difference), append(paths, d.path())
		files[d.path()] = l.Archive
	}
	if known := rootFS.DiffIDs; len(known) > len(differences) || !slices.Equal(known, differences[:len(known)]) {
		return errors.New("the layers of the base image are not those that its configuration lists")
	}
	rootFS.DiffIDs = differences

	data := map[string][]byte{}
	var err error
	encode := func(value any) []byte {
		encoded, e := json.Marshal(value)
		err = errors.Join(err, e)
		return encoded
	}
	blob := func(value any, mediaType string) descriptor {
		encoded := encode(value)
		digest, size, _ := digestOf(bytes.NewReader(encoded))
		d := descriptor{MediaType: mediaType, Digest: digest, Size: size}
		data[d.path()] = encoded
		return d
	}
	config["rootfs"] = encode(rootFS)
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	configBlob := blob(config, "application/vnd.oci.image.config.v1+json")
	manifest := blob(map[string]any{
		"schemaVersion": 2, "mediaType": manifestType, "config": configBlob, "layers": layers}, manifestType)
	manifest.Annotations = map[string]string{
		"io.containerd.image.name":          o.Name,
		"org.opencontainers.image.ref.name": o.Name[strings.LastIndexByte(o.Name, ':')+1:],
	}
	data["oci-layout"] = []byte(`{"imageLayoutVersion":"1.0.0"}`)
	data["index.json"] = encode(map[string]any{"schemaVersion": 2, "manifests": []descriptor{manifest}})
	data["manifest.json"] = encode([]map[string]any{{
		"Config": configBlob.path(), "RepoTags": []string{o.Name}, "Layers": paths}})
	if err != nil {
		return err
	}
	return writeArchive(o.Output, data, files)
}

// writeArchive takes contents and paths of files by name.
func writeArchive(archive string, data map[string][]byte, files map[string]string) error {
	nodes := tree{}
	for name, d := range data {
		nodes[name] = &node{kind: regular, mode: 0o644, content: content{data: d}}
	}
	for name, f := range files {
		nodes[name] = &node{kind: regular, mode: 0o644, content: content{path: f}}
	}
	return writeLayer(archive, nodes)
}

// runImage runs the program of an image or another command in it, without a
// container engine. It is for tests, as this doesn't change the user.
func runImage(archive string, command []string) error {
	return withTemporary(func(directory string) error {
		if err := extract([]layer{{Archive: archive}}, directory+"/archive", false); err != nil {
			return err
		}
		var manifests []struct {
			Config string
			Layers []string
		}
		if err := readJSON(directory+"/archive/manifest.json", &manifests); err != nil {
			return err
		}
		var image struct {
			Config struct {
				Cmd, Entrypoint, Env []string
				WorkingDir           string
			} `json:"config"`
			History []struct {
				Empty bool `json:"empty_layer"`
			} `json:"history"`
		}
		if err := readJSON(path.Join(directory, "archive", manifests[0].Config), &image); err != nil {
			return err
		}
		var layers []layer
		for _, l := range manifests[0].Layers {
			layers = append(layers, layer{Archive: path.Join(directory, "archive", l)})
		}
		count := 0
		for _, h := range image.History {
			if !h.Empty {
				count++
			}
		}
		if count != len(layers) {
			return fmt.Errorf("the history has %d layers, but there are %d", count, len(layers))
		}
		if err := extract(layers, directory+"/image", false); err != nil {
			return err
		}
		m, err := newMachine(directory, []string{directory + "/image"}, nil, nil)
		if err != nil {
			return err
		}
		m.output = os.Stdout
		c := image.Config
		if len(command) == 0 {
			command = append(slices.Clone(c.Entrypoint), c.Cmd...)
		}
		return m.run(step{Args: command, Directory: c.WorkingDir, Env: c.Env})
	})
}
