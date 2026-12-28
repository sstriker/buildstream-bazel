// convert-dockerfile writes targets for Bazel or Bonanza that build the same
// image as a Dockerfile. See ../../README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/sstriker/buildstream-bazel/dockerfile/internal/graph"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/lock"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/plan"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/recognize"
)

type values map[string]string

func (v values) String() string { return "" }

func (v values) Set(s string) error {
	key, value, ok := strings.Cut(s, "=")
	if !ok {
		value = os.Getenv(key)
	}
	v[key] = value
	return nil
}

type options struct {
	architecture string
	arguments    values
	context      string
	dockerfile   string
	name         string
	workspace    string
	recognizers  string
	snapshot     string
	tag          string
	target       string
	update       bool
}

func main() {
	o := options{arguments: values{}}
	flag.StringVar(&o.architecture, "architecture", "amd64", "`architecture` of the image")
	flag.Var(o.arguments, "build-arg", "`name=value` of an ARG, may be repeated")
	flag.StringVar(&o.context, "context", "", "`directory` with the build context (default: that of the Dockerfile)")
	flag.StringVar(&o.name, "name", "image", "`name` of the target, and what the names of repositories start with")
	flag.StringVar(&o.recognizers, "recognizers", "", "`directory` with *.star files that add or replace recognizers")
	flag.StringVar(&o.snapshot, "snapshot", "", "`time` as of which to install packages, such as 20261220T000000Z (default: now)")
	flag.StringVar(&o.tag, "tag", "", "`repository:tag` of the image once loaded (default: <name>:latest)")
	flag.StringVar(&o.target, "target", "", "`stage` to build")
	flag.BoolVar(&o.update, "update-lock", false, "look up images and packages that the lock file doesn't have")
	flag.StringVar(&o.workspace, "workspace", ".", "`directory` with MODULE.bazel")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: convert-dockerfile [flags] <Dockerfile>\n\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	o.dockerfile = flag.Arg(0)
	if err := convert(context.Background(), o); err != nil {
		fmt.Fprintln(os.Stderr, "convert-dockerfile:", err)
		os.Exit(1)
	}
}

func convert(ctx context.Context, o options) error {
	if o.context == "" {
		o.context = filepath.Dir(o.dockerfile)
	}
	name, err := filepath.Rel(o.context, o.dockerfile)
	if err != nil || strings.HasPrefix(name, "..") {
		return fmt.Errorf("%s is not in the build context %s", o.dockerfile, o.context)
	}
	dockerfile, err := os.ReadFile(o.dockerfile)
	if err != nil {
		return err
	}
	lockPath := o.dockerfile + ".lock.json"
	pinned, err := lock.Read(lockPath)
	if err != nil {
		return fmt.Errorf("%s: %w", lockPath, err)
	}
	platform := ocispecs.Platform{OS: "linux", Architecture: o.architecture}
	resolver := &lock.Resolver{Lock: pinned, Platform: platform, Update: o.update}
	g, err := graph.Load(ctx, dockerfile, graph.Options{
		BuildArgs: o.arguments, Platform: platform, Resolver: resolver, Target: o.target,
	})
	if err != nil {
		return err
	}
	var overrides fs.FS
	if o.recognizers != "" {
		overrides = os.DirFS(o.recognizers)
	}
	recognizers, err := recognize.Load(overrides)
	if err != nil {
		return err
	}
	p, err := plan.New(g, recognizers)
	if err != nil {
		return err
	}
	if len(p.Result) == 0 {
		return errors.New("the image has no layers")
	}
	if err := lockPackages(ctx, o, pinned, p); err != nil {
		return err
	}
	if o.update {
		resolver.Prune()
		data, err := pinned.Marshal()
		if err != nil {
			return err
		}
		if err := os.WriteFile(lockPath, data, 0o644); err != nil {
			return err
		}
	}
	return write(o.context, filepath.ToSlash(name), o, g, p, pinned)
}

func lockPackages(ctx context.Context, o options, pinned *lock.Lock, p *plan.Plan) error {
	snapshot := o.snapshot
	if snapshot == "" {
		snapshot = time.Now().UTC().Format("20060102T000000Z")
	}
	installer := lock.Installer{Architecture: o.architecture, Snapshot: snapshot}
	used := map[string]bool{}
	for _, l := range p.Layers {
		if l.Kind != plan.Packages {
			continue
		}
		key := plan.PackagesKey(l)
		used[key] = true
		if pinned.Packages[key] != nil {
			continue
		}
		if !o.update {
			return fmt.Errorf("the lock file doesn't have the packages %s: use --update-lock", l.Request())
		}
		image := pinned.Images[plan.BaseOf(l)]
		if image == nil {
			return fmt.Errorf("%s: packages can only be installed in an image", l.Comments[0])
		}
		packages, err := installer.Resolve(ctx, image, l.Request())
		if err != nil {
			return fmt.Errorf("%s: %w", l.Comments[0], err)
		}
		pinned.Packages[key] = packages
	}
	for key := range pinned.Packages {
		if !used[key] {
			delete(pinned.Packages, key)
		}
	}
	return nil
}

func write(directory, name string, o options, g *graph.Graph, p *plan.Plan, pinned *lock.Lock) error {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	workspace, err := filepath.Abs(o.workspace)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(workspace, absolute)
	if err != nil || strings.HasPrefix(relative, "..") {
		return fmt.Errorf("%s is not below the workspace %s", directory, workspace)
	}
	if relative == "." {
		return errors.New("the build context needs to be a subdirectory of the workspace, as it is watched for changes")
	}
	ignore, err := os.ReadFile(filepath.Join(directory, name+".dockerignore"))
	if errors.Is(err, os.ErrNotExist) {
		ignore, err = os.ReadFile(filepath.Join(directory, ".dockerignore"))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	exclude, err := plan.Ignored(string(ignore))
	if err != nil {
		return err
	}
	config, err := json.Marshal(imageConfig(g, p))
	if err != nil {
		return err
	}
	tag := o.tag
	if tag == "" {
		tag = o.name + ":latest"
	}
	module := name + ".MODULE.bazel"
	planOptions := plan.Options{
		Name:       o.name,
		Package:    filepath.ToSlash(relative),
		Dockerfile: name,
		// Files that this writes don't end up in the image.
		Exclude: append(exclude, "BUILD.bazel", module, name+".lock.json"),
		Tag:     tag,
		Lock:    pinned,
		Config:  config,
	}
	for file, generate := range map[string]func(plan.Options) ([]byte, error){"BUILD.bazel": p.Build, module: p.Module} {
		data, err := generate(planOptions)
		if err != nil {
			return err
		}
		if err := replace(filepath.Join(directory, file), name, data); err != nil {
			return err
		}
	}
	return nil
}

// replace doesn't overwrite files that are for something else.
func replace(path, dockerfile string, data []byte) error {
	existing, err := os.ReadFile(path)
	if err == nil && !strings.HasPrefix(string(existing), plan.Header(dockerfile)) {
		return fmt.Errorf("%s exists, but wasn't generated by this program for %s", path, dockerfile)
	}
	return os.WriteFile(path, data, 0o644)
}

// imageConfig returns the configuration with a history that matches the layers.
func imageConfig(g *graph.Graph, p *plan.Plan) *dockerspec.DockerOCIImage {
	config := *g.Config
	var steps []*graph.Step
	for _, s := range g.Result {
		if s.Image == nil {
			steps = append(steps, s)
		}
	}
	// Entries for the steps are the last ones that have a layer.
	total := 0
	for _, h := range config.History {
		if !h.EmptyLayer {
			total++
		}
	}
	base := total - len(steps)
	var history []ocispecs.History
	for _, h := range config.History {
		if h.EmptyLayer {
			history = append(history, h)
			continue
		}
		if base > 0 {
			base--
			history = append(history, h)
			continue
		}
		layers := p.LayersOf(steps[0])
		steps = steps[1:]
		if layers == 0 {
			h.EmptyLayer = true
			history = append(history, h)
		}
		for range layers {
			history = append(history, h)
		}
	}
	config.History = history
	return &config
}
