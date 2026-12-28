package lock

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"golang.org/x/sync/errgroup"
)

// Package is an entry of a package index, or of what is installed.
type Package struct {
	Name     string
	Version  string
	File     File
	depends  []alternatives
	extra    []alternatives
	provides []dependency
}

type dependency struct{ name, relation, version string }

// alternatives are dependencies of which one suffices.
type alternatives []dependency

var dependencyPattern = regexp.MustCompile(`^([a-z0-9][a-z0-9+.-]*)(?::\w+)?(?:\s*\(\s*([<>=]+)\s*([^\s)]+)\s*\))?`)

func parseDependencies(field string) []alternatives {
	var result []alternatives
	for _, clause := range strings.Split(field, ",") {
		var a alternatives
		for _, d := range strings.Split(clause, "|") {
			if m := dependencyPattern.FindStringSubmatch(strings.TrimSpace(d)); m != nil {
				a = append(a, dependency{m[1], m[2], m[3]})
			}
		}
		if len(a) > 0 {
			result = append(result, a)
		}
	}
	return result
}

// parsePackages reads an index, or the status file of dpkg.
func parsePackages(r io.Reader, architecture, prefix string, add func(*Package)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(nil, 16<<20)
	fields := map[string]string{}
	finish := func() {
		installed := fields["Status"] == "" || strings.HasSuffix(fields["Status"], " installed")
		if a := fields["Architecture"]; fields["Package"] != "" && installed && (a == architecture || a == "all") {
			p := &Package{
				Name:    fields["Package"],
				Version: fields["Version"],
				File:    File{SHA256: fields["SHA256"], URL: prefix + fields["Filename"]},
				depends: append(parseDependencies(fields["Pre-Depends"]), parseDependencies(fields["Depends"])...),
				extra:   parseDependencies(fields["Recommends"]),
			}
			for _, a := range parseDependencies(fields["Provides"]) {
				p.provides = append(p.provides, a...)
			}
			add(p)
		}
		fields = map[string]string{}
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			finish()
		} else if key, value, ok := strings.Cut(line, ": "); ok && line[0] != ' ' {
			fields[key] = value
		}
	}
	finish()
	return scanner.Err()
}

// distribution has where to download packages from as of a certain time.
type distribution struct {
	archives   []archive
	components []string
}

type archive struct {
	// url has %s in place of the time.
	url    string
	suites []string
}

func distributionOf(release map[string]string) (*distribution, error) {
	name := release["VERSION_CODENAME"]
	switch release["ID"] {
	case "ubuntu":
		return &distribution{
			archives:   []archive{{"https://snapshot.ubuntu.com/ubuntu/%s/", []string{name, name + "-updates", name + "-security"}}},
			components: []string{"main", "universe"},
		}, nil
	case "debian":
		return &distribution{
			archives: []archive{
				{"https://snapshot.debian.org/archive/debian/%s/", []string{name, name + "-updates"}},
				{"https://snapshot.debian.org/archive/debian-security/%s/", []string{name + "-security"}},
			},
			components: []string{"main"},
		}, nil
	}
	return nil, fmt.Errorf("installing packages of %q is not supported yet", release["ID"])
}

// Index has all packages that can be installed.
type Index struct {
	// available has the newest versions, and versions all.
	available map[string]*Package
	versions  map[string][]*Package
	providers map[string][]*Package
}

func (x *Index) add(p *Package) {
	x.versions[p.Name] = append(x.versions[p.Name], p)
	if previous := x.available[p.Name]; previous != nil && compareVersions(previous.Version, p.Version) >= 0 {
		return
	}
	x.available[p.Name] = p
}

func (x *Index) finish() {
	x.providers = map[string][]*Package{}
	for _, p := range x.available {
		for _, d := range p.provides {
			x.providers[d.name] = append(x.providers[d.name], p)
		}
	}
	for _, p := range x.providers {
		sort.Slice(p, func(i, j int) bool { return p[i].Name < p[j].Name })
	}
}

func fetchIndex(ctx context.Context, d *distribution, snapshot, architecture string) (*Index, error) {
	type source struct {
		root, url string
		data      []byte
	}
	var sources []*source
	for _, a := range d.archives {
		root := fmt.Sprintf(a.url, snapshot)
		for _, suite := range a.suites {
			for _, component := range d.components {
				sources = append(sources, &source{
					root: root, url: fmt.Sprintf("%sdists/%s/%s/binary-%s/Packages.gz", root, suite, component, architecture),
				})
			}
		}
	}
	group, ctx := errgroup.WithContext(ctx)
	for _, s := range sources {
		group.Go(func() (err error) {
			s.data, err = fetch(ctx, s.url)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	index := &Index{available: map[string]*Package{}, versions: map[string][]*Package{}}
	for _, s := range sources {
		r, err := gzip.NewReader(bytes.NewReader(s.data))
		if err != nil {
			return nil, err
		}
		if err := parsePackages(r, architecture, s.root, index.add); err != nil {
			return nil, err
		}
	}
	index.finish()
	return index, nil
}

// state is what is installed, or will be.
type state struct {
	index     *Index
	installed map[string]*Package
	selected  map[string]*Package
}

func (s *state) current(name string) *Package {
	if p := s.selected[name]; p != nil {
		return p
	}
	return s.installed[name]
}

func (s *state) isSatisfied(a alternatives) bool {
	for _, d := range a {
		if p := s.current(d.name); p != nil && satisfies(p.Version, d.relation, d.version) {
			return true
		}
		for _, packages := range []map[string]*Package{s.installed, s.selected} {
			for name := range packages {
				if provides(s.current(name), d) {
					return true
				}
			}
		}
	}
	return false
}

func provides(p *Package, d dependency) bool {
	for _, v := range p.provides {
		// Without a version, it only satisfies dependencies that have none either.
		if v.name == d.name && (d.relation == "" || v.version != "" && satisfies(v.version, d.relation, d.version)) {
			return true
		}
	}
	return false
}

// candidate returns the package to install for a dependency, or nil.
func (s *state) candidate(a alternatives) *Package {
	for _, d := range a {
		if p := s.index.available[d.name]; p != nil && satisfies(p.Version, d.relation, d.version) {
			return p
		}
	}
	for _, d := range a {
		for _, p := range s.index.providers[d.name] {
			if provides(p, d) {
				return p
			}
		}
	}
	return nil
}

// find returns a package by <name> or <name>=<version>, which can be a pattern.
func (x *Index) find(s *state, name string) (*Package, error) {
	name, version, exact := strings.Cut(name, "=")
	if !exact {
		if p := s.candidate(alternatives{{name: name}}); p != nil {
			return p, nil
		}
		return nil, fmt.Errorf("there is no package %s", name)
	}
	var versions []string
	for _, p := range x.versions[name] {
		if ok, err := path.Match(version, p.Version); err == nil && ok {
			return p, nil
		}
		versions = append(versions, p.Version)
	}
	return nil, fmt.Errorf("there is no version %s of %s, only %s: use --snapshot for a time at which there was", version, name, strings.Join(versions, ", "))
}

// requested returns the packages to install, without what these depend on.
func (s *state) requested(request Request) ([]*Package, error) {
	var result []*Package
	names := map[string]bool{}
	for _, name := range request.Names {
		p, err := s.index.find(s, name)
		if err != nil {
			return nil, err
		}
		names[p.Name] = true
		result = append(result, p)
	}
	if request.Upgrade {
		for _, name := range sortedKeys(s.installed) {
			p := s.index.available[name]
			if !names[name] && p != nil && compareVersions(p.Version, s.installed[name].Version) > 0 {
				result = append(result, p)
			}
		}
	}
	return result, nil
}

// Resolve returns the packages to install, including the ones that already
// installed ones need to be replaced by.
func (x *Index) Resolve(installed map[string]*Package, request Request) ([]*Package, error) {
	s := &state{index: x, installed: installed, selected: map[string]*Package{}}
	var queue []*Package
	choose := func(p *Package) {
		if c := s.current(p.Name); c == nil || compareVersions(c.Version, p.Version) != 0 {
			s.selected[p.Name] = p
			queue = append(queue, p)
		}
	}
	requested, err := s.requested(request)
	if err != nil {
		return nil, err
	}
	for _, p := range requested {
		choose(p)
	}
	for {
		for len(queue) > 0 {
			p := queue[0]
			queue = queue[1:]
			for _, a := range p.depends {
				if s.isSatisfied(a) {
					continue
				}
				c := s.candidate(a)
				if c == nil {
					return nil, fmt.Errorf("%s needs %s, which isn't available", p.Name, a[0].name)
				}
				choose(c)
			}
			for _, a := range p.extra {
				if request.Recommends && !s.isSatisfied(a) {
					if c := s.candidate(a); c != nil {
						choose(c)
					}
				}
			}
		}
		// Packages of the image may need a version that got replaced.
		for _, name := range sortedKeys(installed) {
			if s.selected[name] != nil {
				continue
			}
			for _, a := range installed[name].depends {
				if c := x.available[name]; !s.isSatisfied(a) && c != nil {
					choose(c)
					break
				}
			}
		}
		if len(queue) == 0 {
			break
		}
	}
	var result []*Package
	for _, name := range sortedKeys(s.selected) {
		result = append(result, s.selected[name])
	}
	return result, nil
}

func sortedKeys(m map[string]*Package) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// installedIn returns the distribution of an image, and its packages.
func installedIn(ctx context.Context, image *Image, architecture string) (map[string]string, map[string]*Package, error) {
	files := map[string][]byte{}
	for _, layer := range image.Layers {
		err := image.readLayer(ctx, layer, func(r io.Reader) error {
			g, err := gzip.NewReader(r)
			if err != nil {
				return err
			}
			for t := tar.NewReader(g); ; {
				header, err := t.Next()
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				name := path.Clean("/" + header.Name)
				if header.Typeflag == tar.TypeReg && slices.Contains([]string{"/usr/lib/os-release", "/etc/os-release", "/var/lib/dpkg/status"}, name) {
					if files[path.Base(name)], err = io.ReadAll(t); err != nil {
						return err
					}
				}
			}
		})
		if err != nil {
			return nil, nil, err
		}
	}
	release := map[string]string{}
	for _, line := range strings.Split(string(files["os-release"]), "\n") {
		key, value, _ := strings.Cut(line, "=")
		release[key] = strings.Trim(value, `"`)
	}
	installed := map[string]*Package{}
	err := parsePackages(bytes.NewReader(files["status"]), architecture, "", func(p *Package) { installed[p.Name] = p })
	return release, installed, err
}

// Installer resolves packages. It downloads each index only once.
type Installer struct {
	Architecture string
	Snapshot     string
	indices      map[string]*Index
}

// Request is what to install.
type Request struct {
	// Names can have a version, as in curl=8.5.0-2.
	Names      []string
	Recommends bool
	// Upgrade is whether to replace installed packages that have a newer version.
	Upgrade bool
}

func (r Request) String() string {
	words := slices.Clone(r.Names)
	if r.Upgrade {
		words = append([]string{"(upgrades)"}, words...)
	}
	if r.Recommends {
		words = append(words, "(with recommended ones)")
	}
	return strings.Join(words, " ")
}

// PackagesKey returns the key of Lock.Packages.
func PackagesKey(image string, request Request) string { return image + " " + request.String() }

// Resolve returns the packages to add to those that are in an image.
func (i *Installer) Resolve(ctx context.Context, image *Image, request Request) (*Packages, error) {
	release, installed, err := installedIn(ctx, image, i.Architecture)
	if err != nil {
		return nil, err
	}
	name := release["ID"] + " " + release["VERSION_CODENAME"]
	if i.indices[name] == nil {
		d, err := distributionOf(release)
		if err != nil {
			return nil, err
		}
		index, err := fetchIndex(ctx, d, i.Snapshot, i.Architecture)
		if err != nil {
			return nil, err
		}
		if i.indices == nil {
			i.indices = map[string]*Index{}
		}
		i.indices[name] = index
	}
	packages, err := i.indices[name].Resolve(installed, request)
	if err != nil {
		return nil, err
	}
	result := &Packages{Requested: request.Names, Snapshot: i.Snapshot, Files: []File{}}
	for _, p := range packages {
		result.Files = append(result.Files, p.File)
	}
	return result, nil
}
