package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Names that mark what a layer removes from the ones before it.
const (
	whiteoutPrefix = ".wh."
	opaqueMarker   = ".wh..wh..opq"
)

// created is the modification time of all files, so that layers are the same
// each time that they get created. Bonanza's workers have it as well.
var created = time.Unix(946684800, 0)

// layer is an archive, of which there can be an index as well. In JSON, it can
// be just the path of the archive.
type layer struct {
	Archive string `json:"archive"`
	Index   string `json:"index"`
}

func (l *layer) UnmarshalJSON(data []byte) error {
	if data[0] == '"' {
		return json.Unmarshal(data, &l.Archive)
	}
	type plain layer
	return json.Unmarshal(data, (*plain)(l))
}

// normalize returns a path relative to the root directory, which is "".
func normalize(p string) string { return strings.TrimPrefix(path.Clean("/"+p), "/") }

// below returns whether a path is in a directory, at any depth.
func below(p, directory string) bool {
	return p != directory && (directory == "" || strings.HasPrefix(p, directory+"/"))
}

func parentOf(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// decompress returns a reader of what an archive has without compression.
func decompress(name string, r io.Reader) (io.Reader, error) {
	b := bufio.NewReaderSize(r, 1<<20)
	magic, _ := b.Peek(6)
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		return gzip.NewReader(b)
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return nil, fmt.Errorf("%s: zstd is not supported yet", name)
	case bytes.HasPrefix(magic, []byte{0xfd, '7', 'z', 'X', 'Z', 0}):
		return nil, fmt.Errorf("%s: xz is not supported yet", name)
	}
	return b, nil
}

// readLayer calls a function for each member of an archive.
func readLayer(archive string, f func(*tar.Header, io.Reader) error) error {
	file, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer file.Close()
	r, err := decompress(archive, file)
	if err != nil {
		return err
	}
	for t := tar.NewReader(r); ; {
		header, err := t.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", archive, err)
		}
		if err := f(header, t); err != nil {
			return fmt.Errorf("%s: %s: %w", archive, header.Name, err)
		}
	}
}

type kind string

const (
	directory kind = "directory"
	regular   kind = "file"
	symlink   kind = "link"
	hardLink  kind = "hard link"
	// whiteout is the absence of a file that a layer before this one has.
	whiteout kind = "whiteout"
	other    kind = "other"
)

func kindOf(h *tar.Header) kind {
	switch h.Typeflag {
	case tar.TypeDir:
		return directory
	case tar.TypeReg:
		return regular
	case tar.TypeSymlink:
		return symlink
	case tar.TypeLink:
		return hardLink
	}
	return other
}

type owner struct{ user, group int }

// content is where the data of a file is.
type content struct {
	data []byte
	// path is a file, or an archive if member is set.
	path   string
	member string
}

func (c content) read() ([]byte, error) {
	switch {
	case c.member != "":
		contents, err := readMembers([]content{c})
		return contents[c.path][c.member], err
	case c.path != "":
		return os.ReadFile(c.path)
	}
	return c.data, nil
}

// readMembers returns the data of files in archives, by reading each just once.
func readMembers(files []content) (map[string]map[string][]byte, error) {
	result := map[string]map[string][]byte{}
	for _, c := range files {
		if result[c.path] == nil {
			result[c.path] = map[string][]byte{}
		}
		result[c.path][c.member] = nil
	}
	for archive, members := range result {
		err := readLayer(archive, func(h *tar.Header, r io.Reader) (err error) {
			if _, ok := members[h.Name]; ok {
				members[h.Name], err = io.ReadAll(r)
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// node is a file. Hard links have the same one.
type node struct {
	kind    kind
	mode    int64
	owner   owner
	target  string
	content content
	// opaque directories don't have what is in the layers before.
	opaque bool
}

// member is an entry of the index of a layer.
type member struct {
	Name   string `json:"name"`
	Kind   kind   `json:"kind"`
	Mode   int64  `json:"mode"`
	User   int    `json:"user,omitempty"`
	Group  int    `json:"group,omitempty"`
	Target string `json:"target,omitempty"`
}

func readIndex(l layer) ([]member, error) {
	result := []member{}
	if l.Index != "" {
		return result, readJSON(l.Index, &result)
	}
	err := readLayer(l.Archive, func(h *tar.Header, _ io.Reader) error {
		result = append(result, member{h.Name, kindOf(h), h.Mode & 0o7777, h.Uid, h.Gid, h.Linkname})
		return nil
	})
	return result, err
}

// writeIndex allows for finding out what a layer has without reading all of it.
func writeIndex(o *options) error {
	members, err := readIndex(o.Layers[0])
	if err != nil {
		return err
	}
	return writeJSON(o.Output, members)
}

// tree has the files of layers by path, without extracting these.
type tree map[string]*node

func readTree(layers ...layer) (tree, error) {
	t := tree{"": {kind: directory, mode: 0o755}}
	for _, l := range layers {
		members, err := readIndex(l)
		if err != nil {
			return nil, err
		}
		if err := t.apply(l.Archive, members); err != nil {
			return nil, err
		}
	}
	return t, nil
}

func (t tree) apply(archive string, members []member) error {
	added := tree{}
	// Whiteouts only apply to the layers before, irrespective of their order.
	for _, m := range members {
		p := normalize(m.Name)
		parent, name := parentOf(p), path.Base(p)
		switch {
		case name == opaqueMarker:
			t.removeBelow(parent)
		case strings.HasPrefix(name, whiteoutPrefix):
			t.remove(path.Join(parent, strings.TrimPrefix(name, whiteoutPrefix)))
		case m.Kind == hardLink:
			target := normalize(m.Target)
			if added[p] = added[target]; added[p] == nil {
				added[p] = t[target]
			}
			if added[p] == nil {
				return fmt.Errorf("%s: %s is a link to %s, which doesn't exist", archive, p, target)
			}
		case m.Kind != other:
			n := &node{kind: m.Kind, mode: m.Mode, owner: owner{m.User, m.Group}, target: m.Target}
			if m.Kind == regular {
				n.content = content{path: archive, member: m.Name}
			}
			added[p] = n
		}
	}
	for p, n := range added {
		if previous := t[p]; previous != nil && previous.kind == directory && n.kind != directory {
			t.remove(p)
		}
	}
	maps.Copy(t, added)
	return nil
}

func (t tree) remove(p string) {
	delete(t, p)
	t.removeBelow(p)
}

func (t tree) removeBelow(directory string) {
	for p := range t {
		if below(p, directory) {
			delete(t, p)
		}
	}
}

const maximumLinks = 40

// resolvePath returns a path without symbolic links, whether or not it exists.
// It is relative to a root directory, which it never leaves. If last is false,
// the last part can remain a link.
func resolvePath(p string, last bool, readLink func(string) (string, bool)) (string, error) {
	remaining := strings.Split(normalize(p), "/")
	result := ""
	for links := 0; len(remaining) > 0; {
		name := remaining[0]
		remaining = remaining[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			result = parentOf(result)
			continue
		}
		next := path.Join(result, name)
		if len(remaining) > 0 || last {
			if target, ok := readLink(next); ok {
				if links++; links > maximumLinks {
					return "", fmt.Errorf("too many symbolic links: %s", p)
				}
				if strings.HasPrefix(target, "/") {
					result = ""
				}
				remaining = append(strings.Split(target, "/"), remaining...)
				continue
			}
		}
		result = next
	}
	return result, nil
}

func (t tree) resolve(p string, last bool) (string, error) {
	return resolvePath(p, last, func(p string) (string, bool) {
		if n := t[p]; n != nil && n.kind == symlink {
			return n.target, true
		}
		return "", false
	})
}

// resolveIn is for a directory that is the root of what paths refer to.
func resolveIn(root, p string, last bool) (string, error) {
	return resolvePath(p, last, func(p string) (string, bool) {
		target, err := os.Readlink(filepath.Join(root, p))
		return target, err == nil
	})
}

// extractor creates the directory tree that layers consist of.
type extractor struct {
	root string
	// relative is whether to change links so that these also work if the
	// directory isn't the root.
	relative bool
	modes    map[string]os.FileMode
}

func extract(layers []layer, root string, relative bool) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	x := &extractor{root: root, relative: relative, modes: map[string]os.FileMode{}}
	for _, l := range layers {
		if err := x.layer(l.Archive); err != nil {
			return err
		}
	}
	// Last, as these may prevent creating files.
	for p, mode := range x.modes {
		if info, err := os.Lstat(p); err == nil && info.IsDir() {
			if err := os.Chmod(p, mode); err != nil {
				return err
			}
		}
	}
	return nil
}

func (x *extractor) layer(archive string) error {
	created := map[string]bool{}
	return readLayer(archive, func(h *tar.Header, r io.Reader) error {
		parent, err := resolveIn(x.root, parentOf(normalize(h.Name)), true)
		if err != nil {
			return err
		}
		name := path.Base("/" + normalize(h.Name))
		full := filepath.Join(x.root, parent, name)
		switch {
		case name == opaqueMarker:
			entries, _ := os.ReadDir(filepath.Join(x.root, parent))
			for _, e := range entries {
				if !created[path.Join(parent, e.Name())] {
					if err := os.RemoveAll(filepath.Join(x.root, parent, e.Name())); err != nil {
						return err
					}
				}
			}
			return nil
		case strings.HasPrefix(name, whiteoutPrefix):
			return os.RemoveAll(filepath.Join(x.root, parent, strings.TrimPrefix(name, whiteoutPrefix)))
		}
		for p := path.Join(parent, name); p != "" && !created[p]; p = parentOf(p) {
			created[p] = true
		}
		return x.member(h, r, full)
	})
}

func fileMode(mode int64) os.FileMode {
	result := os.FileMode(mode & 0o777)
	for bit, flag := range map[int64]os.FileMode{0o4000: os.ModeSetuid, 0o2000: os.ModeSetgid, 0o1000: os.ModeSticky} {
		if mode&bit != 0 {
			result |= flag
		}
	}
	return result
}

func (x *extractor) member(h *tar.Header, r io.Reader, full string) error {
	if kindOf(h) == directory {
		if info, err := os.Lstat(full); err == nil && !info.IsDir() {
			if err := os.Remove(full); err != nil {
				return err
			}
		}
		// This isn't necessarily root, so needs access.
		x.modes[full] = fileMode(h.Mode) | 0o700
		return os.MkdirAll(full, 0o755)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	if err := os.RemoveAll(full); err != nil {
		return err
	}
	switch kindOf(h) {
	case symlink:
		target := h.Linkname
		if x.relative && strings.HasPrefix(target, "/") {
			var err error
			if target, err = filepath.Rel(filepath.Dir(full), filepath.Join(x.root, target)); err != nil {
				return err
			}
		}
		return os.Symlink(target, full)
	case hardLink:
		target, err := resolveIn(x.root, h.Linkname, false)
		if err != nil {
			return err
		}
		return os.Link(filepath.Join(x.root, target), full)
	case regular:
		return writeFile(full, r, fileMode(h.Mode)|0o400, h.ModTime)
	}
	// Others are devices, which a sandbox provides by itself.
	return nil
}

func writeFile(name string, r io.Reader, mode os.FileMode, modified time.Time) error {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, mode); err != nil {
		return err
	}
	return os.Chtimes(name, modified, modified)
}

func copyFile(from, to string, mode os.FileMode) error {
	f, err := os.Open(from)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeFile(to, f, mode, created)
}

// writeLayer creates an archive that only depends on the nodes.
func writeLayer(archive string, nodes tree) error {
	var members []content
	for _, n := range nodes {
		if n.content.member != "" {
			members = append(members, n.content)
		}
	}
	contents, err := readMembers(members)
	if err != nil {
		return err
	}
	f, err := os.Create(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	b := bufio.NewWriterSize(f, 1<<20)
	w := &layerWriter{Writer: tar.NewWriter(b), contents: contents, links: map[*node]string{}}
	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		if name != "" {
			if err := w.add(name, nodes[name]); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	}
	return errors.Join(w.Close(), b.Flush(), f.Close())
}

type layerWriter struct {
	*tar.Writer
	contents map[string]map[string][]byte
	links    map[*node]string
}

func (w *layerWriter) add(name string, n *node) error {
	h := &tar.Header{Name: name, Mode: n.mode & 0o7777, Uid: n.owner.user, Gid: n.owner.group, ModTime: created}
	switch n.kind {
	case whiteout:
		h.Typeflag, h.Name, h.Mode = tar.TypeReg, path.Join(parentOf(name), whiteoutPrefix+path.Base(name)), 0o644
		return w.WriteHeader(h)
	case directory:
		h.Typeflag, h.Name = tar.TypeDir, name+"/"
		if err := w.WriteHeader(h); err != nil || !n.opaque {
			return err
		}
		return w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name + "/" + opaqueMarker, Mode: 0o644, ModTime: created})
	case symlink:
		h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, n.target, 0o777
		return w.WriteHeader(h)
	}
	if first := w.links[n]; first != "" {
		h.Typeflag, h.Linkname = tar.TypeLink, first
		return w.WriteHeader(h)
	}
	w.links[n] = name
	h.Typeflag = tar.TypeReg
	if n.content.path == "" || n.content.member != "" {
		data := n.content.data
		if n.content.member != "" {
			data = w.contents[n.content.path][n.content.member]
		}
		h.Size = int64(len(data))
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		_, err := w.Write(data)
		return err
	}
	return w.addFile(h, n.content.path)
}

func (w *layerWriter) addFile(h *tar.Header, name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	h.Size = info.Size()
	if err := w.WriteHeader(h); err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

// changes returns what commands did, given the upper directory of an overlay mount.
func changes(upper string, by owner, ignore func(string) bool) (tree, error) {
	result, links := tree{}, map[uint64]*node{}
	err := filepath.WalkDir(upper, func(full string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := normalize(strings.TrimPrefix(full, upper))
		if name == "" {
			return nil
		}
		if ignore(name) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		status := info.Sys().(*syscall.Stat_t)
		n := &node{mode: int64(status.Mode & 0o7777), owner: by}
		switch status.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			n.kind, n.opaque = directory, isOpaque(full)
		case syscall.S_IFLNK:
			n.kind = symlink
			if n.target, err = os.Readlink(full); err != nil {
				return err
			}
		case syscall.S_IFREG:
			n.kind, n.content = regular, content{path: full}
			if links[status.Ino] == nil {
				links[status.Ino] = n
			}
			n = links[status.Ino]
		case syscall.S_IFCHR:
			if status.Rdev != 0 {
				return nil
			}
			n = &node{kind: whiteout}
		default:
			return nil
		}
		result[name] = n
		return nil
	})
	return result, err
}

func isOpaque(name string) bool {
	value := make([]byte, 1)
	n, err := syscall.Getxattr(name, "user.overlay.opaque", value)
	return err == nil && n == 1 && value[0] == 'y'
}
