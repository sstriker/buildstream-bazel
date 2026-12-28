package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// action is one of those in internal/graph/graph.go.
type action struct {
	Kind   string `json:"kind"`
	Path   string `json:"path"`
	Source string `json:"source"`
	// Step has the files to copy, or is nil for the build context.
	Step *string `json:"step"`

	Contents bool     `json:"contents"`
	Data     []byte   `json:"data"`
	Exclude  []string `json:"exclude"`
	Mode     int64    `json:"mode"`
	Owner    string   `json:"owner"`
	Target   string   `json:"target"`
	Unpack   bool     `json:"unpack"`
	Wildcard bool     `json:"wildcard"`
}

// parseOwner returns the numbers of <user>[:<group>].
func parseOwner(name string, t tree) (*owner, error) {
	if name == "" {
		return nil, nil
	}
	user, group, ok := strings.Cut(name, ":")
	result := &owner{}
	var err error
	if result.user, err = lookUp(user, "etc/passwd", t); err != nil {
		return nil, err
	}
	result.group = result.user
	if ok && group != "" {
		result.group, err = lookUp(group, "etc/group", t)
	}
	return result, err
}

func lookUp(name, file string, t tree) (int, error) {
	if number, err := strconv.Atoi(name); err == nil {
		return number, nil
	}
	resolved, err := t.resolve(file, true)
	if err != nil {
		return 0, err
	}
	if n := t[resolved]; n != nil {
		data, err := n.content.read()
		if err != nil {
			return 0, err
		}
		for line := range strings.Lines(string(data)) {
			if fields := strings.Split(line, ":"); len(fields) > 2 && fields[0] == name {
				return strconv.Atoi(strings.TrimSpace(fields[2]))
			}
		}
	}
	return 0, fmt.Errorf("/%s doesn't have %s", file, name)
}

// contextTree returns a tree given the paths of files by their path in the
// build context.
func contextTree(files map[string]string) (tree, error) {
	t := tree{"": {kind: directory, mode: 0o755}}
	for name, file := range files {
		for p := parentOf(name); p != "" && t[p] == nil; p = parentOf(p) {
			t[p] = &node{kind: directory, mode: 0o755}
		}
		info, err := os.Stat(file)
		if err != nil {
			return nil, err
		}
		// Build systems don't preserve other permissions.
		mode := int64(0o644)
		if info.Mode()&0o100 != 0 {
			mode = 0o755
		}
		t[name] = &node{kind: regular, mode: mode, content: content{path: file}}
	}
	return t, nil
}

// copier does what COPY, ADD and WORKDIR do.
type copier struct {
	tree    tree
	context tree
	sources map[string]tree
	added   tree
	// origins has files of the build context by where they get copied to.
	origins map[string]string
}

func newCopier(t, context tree, sources map[string]tree) *copier {
	return &copier{tree: t, context: context, sources: sources, added: tree{}, origins: map[string]string{}}
}

func copyFiles(o *options) error {
	files := map[string]string{}
	if len(o.Context) > 0 {
		if err := json.Unmarshal(o.Context, &files); err != nil {
			return err
		}
	}
	context, err := contextTree(files)
	if err != nil {
		return err
	}
	sources := map[string]tree{}
	for name, layers := range o.Sources {
		if sources[name], err = readTree(layers...); err != nil {
			return err
		}
	}
	t, err := readTree(o.Layers...)
	if err != nil {
		return err
	}
	c := newCopier(t, context, sources)
	for _, a := range o.Actions {
		if err := c.apply(a); err != nil {
			return err
		}
	}
	return writeLayer(o.Output, c.added)
}

func (c *copier) add(p string, n *node) { c.added[p], c.tree[p] = n, n }

// mkdir creates directories that don't exist, including the ones that these are in.
func (c *copier) mkdir(p string, mode int64, by owner) {
	if p == "" || c.tree[p] != nil {
		return
	}
	c.mkdir(parentOf(p), mode, by)
	c.add(p, &node{kind: directory, mode: mode, owner: by})
}

func or(mode, fallback int64) int64 {
	if mode != 0 {
		return mode
	}
	return fallback
}

func (c *copier) apply(a action) error {
	by, err := parseOwner(a.Owner, c.tree)
	if err != nil {
		return err
	}
	var who owner
	if by != nil {
		who = *by
	}
	p, err := c.tree.resolve(a.Path, a.Kind != "symlink")
	if err != nil {
		return err
	}
	switch a.Kind {
	case "mkdir":
		c.mkdir(p, or(a.Mode, 0o755), who)
	case "mkfile":
		c.mkdir(parentOf(p), 0o755, owner{})
		c.add(p, &node{kind: regular, mode: or(a.Mode, 0o644), owner: who, content: content{data: a.Data}})
	case "symlink":
		c.mkdir(parentOf(p), 0o755, owner{})
		c.add(p, &node{kind: symlink, owner: who, target: a.Target})
	case "copy":
		return c.copy(a, p, by)
	default:
		return fmt.Errorf("%s is not supported yet", a.Kind)
	}
	return nil
}

func (c *copier) copy(a action, p string, by *owner) error {
	source := c.context
	if a.Step != nil {
		source = c.sources[*a.Step]
	}
	names := []string{normalize(a.Source)}
	if a.Wildcard && strings.ContainsAny(names[0], `*?[`) {
		pattern := names[0]
		names = nil
		for name := range source {
			if ok, err := path.Match(pattern, name); err != nil {
				return err
			} else if ok && name != "" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		if len(names) == 0 {
			return fmt.Errorf("nothing matches %s", a.Source)
		}
	}
	// As BuildKit does it, directories that this creates get the mode and owner.
	mode := or(a.Mode, 0o755)
	var who owner
	if by != nil {
		who = *by
	}
	if strings.HasSuffix(a.Path, "/") {
		c.mkdir(p, mode, who)
	}
	into := c.tree[p] != nil && c.tree[p].kind == directory
	for _, name := range names {
		resolved, err := source.resolve(name, true)
		if err != nil {
			return err
		}
		n := source[resolved]
		if n == nil {
			return fmt.Errorf("%s does not exist", a.Source)
		}
		target := p
		if into && !(n.kind == directory && a.Contents) {
			target = path.Join(p, path.Base(name))
		}
		if n.kind != directory {
			if a.Unpack {
				if ok, err := c.unpack(n, p, by); ok || err != nil {
					if err != nil {
						return fmt.Errorf("%s: %w", name, err)
					}
					continue
				}
			}
			c.mkdir(parentOf(target), mode, who)
			if err := c.place(a, target, n, by, resolved); err != nil {
				return err
			}
			continue
		}
		c.mkdir(target, mode, who)
		if err := c.copyDirectory(a, target, source, resolved, by); err != nil {
			return err
		}
	}
	return nil
}

func (c *copier) copyDirectory(a action, target string, source tree, from string, by *owner) error {
	var names []string
	for name := range source {
		if below(name, from) {
			names = append(names, name)
		}
	}
	// Has directories before what is in these.
	slices.Sort(names)
	for _, name := range names {
		relative := strings.TrimPrefix(strings.TrimPrefix(name, from), "/")
		if excluded(relative, a.Exclude) {
			continue
		}
		if err := c.place(a, path.Join(target, relative), source[name], by, name); err != nil {
			return err
		}
	}
	return nil
}

func (c *copier) place(a action, p string, n *node, by *owner, origin string) error {
	// Existing directories get the mode and owner of the source. Links to
	// directories remain, but links to files get replaced.
	resolved, err := c.tree.resolve(p, n.kind == directory)
	if err != nil {
		return err
	}
	existing := c.tree[resolved]
	if existing != nil && existing.kind == directory && n.kind != directory {
		return fmt.Errorf("can't replace the directory /%s by a file", resolved)
	}
	copied := *n
	copied.mode = or(a.Mode, n.mode)
	if by != nil {
		copied.owner = *by
	}
	c.add(resolved, &copied)
	if a.Step == nil && n.kind == regular {
		c.origins[resolved] = origin
	}
	return nil
}

// unpack returns false if a file isn't an archive.
func (c *copier) unpack(n *node, p string, by *owner) (bool, error) {
	data, err := n.content.read()
	if err != nil {
		return false, err
	}
	r, err := decompress("the archive", bytes.NewReader(data))
	if err != nil {
		return false, err
	}
	t := tar.NewReader(r)
	for first := true; ; first = false {
		h, err := t.Next()
		if first && err != nil {
			// Also if compressed, only archives get unpacked.
			return false, nil
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		c.mkdir(p, 0o755, owner{})
		if err := c.unpackMember(h, t, p, by); err != nil {
			return false, err
		}
	}
}

func (c *copier) unpackMember(h *tar.Header, r io.Reader, p string, by *owner) error {
	target, err := c.tree.resolve(path.Join(p, normalize(h.Name)), kindOf(h) == directory)
	if err != nil {
		return err
	}
	who := owner{h.Uid, h.Gid}
	if by != nil {
		who = *by
	}
	c.mkdir(parentOf(target), 0o755, owner{})
	switch kindOf(h) {
	case directory:
		c.mkdir(target, h.Mode&0o7777, who)
	case symlink:
		c.add(target, &node{kind: symlink, owner: who, target: h.Linkname})
	case hardLink:
		linked := c.tree[path.Join(p, normalize(h.Linkname))]
		if linked == nil {
			return fmt.Errorf("%s doesn't exist", h.Linkname)
		}
		c.add(target, linked)
	case regular:
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		c.add(target, &node{kind: regular, mode: h.Mode & 0o7777, owner: who, content: content{data: data}})
	}
	return nil
}

var globParts = regexp.MustCompile(`\*\*/|\*\*|\*|\?|[^*?]+`)

// excluded matches paths like glob() of Bazel does, except that patterns which
// start with ! include what earlier ones exclude.
func excluded(p string, patterns []string) bool {
	result := false
	for _, pattern := range patterns {
		pattern, include := strings.CutPrefix(pattern, "!")
		expression := globParts.ReplaceAllStringFunc(pattern, func(part string) string {
			switch part {
			case "**/":
				return "(?:.*/)?"
			case "**":
				return ".*"
			case "*":
				return "[^/]*"
			case "?":
				return "[^/]"
			}
			return regexp.QuoteMeta(part)
		})
		if result == include && regexp.MustCompile("^(?:"+expression+")$").MatchString(p) {
			result = !include
		}
	}
	return result
}

// placed is a file that got built, for link.
type placed struct {
	Mode int64  `json:"mode"`
	Path string `json:"path"`
}

// link adds files that got built to a layer.
func link(o *options) error {
	// This can't use a tree, as the layer can also remove files.
	nodes := tree{}
	for _, l := range o.Layers {
		members, err := readIndex(l)
		if err != nil {
			return err
		}
		t := tree{"": {kind: directory}}
		if err := t.apply(l.Archive, members); err != nil {
			return err
		}
		for p, n := range t {
			nodes[p] = n
		}
		for _, m := range members {
			p := normalize(m.Name)
			if name := path.Base(p); name == opaqueMarker {
				nodes[parentOf(p)].opaque = true
			} else if strings.HasPrefix(name, whiteoutPrefix) {
				nodes[path.Join(parentOf(p), strings.TrimPrefix(name, whiteoutPrefix))] = &node{kind: whiteout}
			}
		}
	}
	for p, f := range o.Files {
		file, err := filepath.Abs(f.Path)
		if err != nil {
			return err
		}
		nodes[p] = &node{kind: regular, mode: f.Mode, content: content{path: file}}
	}
	return writeLayer(o.Output, nodes)
}
