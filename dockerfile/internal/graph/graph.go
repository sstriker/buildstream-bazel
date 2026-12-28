// Package graph turns the LLB that BuildKit has for a Dockerfile into steps that
// each yield one layer of a file system.
package graph

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/moby/buildkit/client/llb"
	"github.com/moby/buildkit/frontend/dockerfile/dockerfile2llb"
	"github.com/moby/buildkit/frontend/dockerui"
	"github.com/moby/buildkit/solver/pb"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	digest "github.com/opencontainers/go-digest"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"
)

// Step is what a single instruction of the Dockerfile does.
type Step struct {
	// Name is unique, and refers to the stage, such as build_2_run.
	Name string
	// Command is the instruction as the Dockerfile has it.
	Command string
	// Parents are the steps whose layers it starts with, in order.
	Parents []*Step

	// One of these is set.
	Image *Image
	Run   *Run
	Copy  *Copy
}

// Image is what FROM refers to.
type Image struct {
	// Ref includes the digest of the manifest.
	Ref string
}

// Run is a command.
type Run struct {
	Args []string
	Env  []string
	Dir  string
	User string
	// Temporary are directories that are empty at first, and not part of the
	// layer. These include caches.
	Temporary []string
}

// Copy modifies files without running anything.
type Copy struct {
	Actions []Action
}

// Action corresponds to those of pb.FileOp.
type Action struct {
	Kind string `json:"kind"`
	// Path is the destination.
	Path string `json:"path"`
	// Source is what gets copied, which can be a pattern.
	Source string `json:"source,omitempty"`
	// Step has the files to copy, or is nil for the build context.
	Step *Step `json:"-"`

	Contents bool     `json:"contents,omitempty"`
	Data     []byte   `json:"data,omitempty"`
	Exclude  []string `json:"exclude,omitempty"`
	Mode     int      `json:"mode,omitempty"`
	Owner    string   `json:"owner,omitempty"`
	Target   string   `json:"target,omitempty"`
	Unpack   bool     `json:"unpack,omitempty"`
	Wildcard bool     `json:"wildcard,omitempty"`
}

// Layers returns all steps whose layers make up the file system after a step.
func (s *Step) Layers() []*Step {
	if s == nil {
		return nil
	}
	return append(append([]*Step{}, s.Parents...), s)
}

// Graph is a Dockerfile.
type Graph struct {
	// Steps are in topological order.
	Steps []*Step
	// Result has the steps whose layers the image consists of.
	Result []*Step
	Config *dockerspec.DockerOCIImage
}

// Options are those of docker build.
type Options struct {
	BuildArgs map[string]string
	Platform  ocispecs.Platform
	Resolver  llb.ImageMetaResolver
	Target    string
}

type converter struct {
	ops      map[digest.Digest]*pb.Op
	metadata map[string]map[string]string
	steps    map[digest.Digest][]*Step
	names    map[string]bool
	graph    *Graph
}

// contextStep stands for the build context, which isn't a step itself.
var contextStep = &Step{Name: "context"}

// Load reads a Dockerfile.
func Load(ctx context.Context, dockerfile []byte, options Options) (*Graph, error) {
	result, err := dockerfile2llb.Dockerfile2LLB(ctx, dockerfile, dockerfile2llb.ConvertOpt{
		Config: dockerui.Config{
			BuildArgs: options.BuildArgs,
			Target:    options.Target,
		},
		MetaResolver:   options.Resolver,
		TargetPlatform: &options.Platform,
	})
	if err != nil {
		return nil, err
	}
	definition, err := result.State.Marshal(ctx, llb.Platform(options.Platform))
	if err != nil {
		return nil, err
	}
	c := converter{
		ops:      map[digest.Digest]*pb.Op{},
		metadata: map[string]map[string]string{},
		steps:    map[digest.Digest][]*Step{},
		names:    map[string]bool{},
		graph:    &Graph{Config: result.Image},
	}
	var last *pb.Op
	for _, data := range definition.Def {
		op := &pb.Op{}
		if err := op.UnmarshalVT(data); err != nil {
			return nil, err
		}
		c.ops[digest.FromBytes(data)] = op
		last = op
	}
	for d, m := range definition.Metadata {
		c.metadata[d.String()] = m.Description
	}
	// The last one only refers to the result.
	if last == nil || len(last.Inputs) == 0 {
		return c.graph, nil
	}
	c.graph.Result, err = c.convert(last.Inputs[0])
	return c.graph, err
}

func (c *converter) convert(input *pb.Input) ([]*Step, error) {
	d := digest.Digest(input.Digest)
	if input.Index != 0 {
		return nil, fmt.Errorf("%s: output %d of a step is used, but only the root directory is supported", c.describe(d), input.Index)
	}
	if steps, ok := c.steps[d]; ok {
		return steps, nil
	}
	op := c.ops[d]
	var inputs [][]*Step
	for _, i := range op.Inputs {
		steps, err := c.convert(i)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, steps)
	}
	steps, err := c.convertOp(d, op, inputs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.describe(d), err)
	}
	c.steps[d] = steps
	return steps, nil
}

func (c *converter) convertOp(d digest.Digest, op *pb.Op, inputs [][]*Step) ([]*Step, error) {
	switch o := op.Op.(type) {
	case *pb.Op_Source:
		if o.Source.Identifier == "local://context" {
			return []*Step{contextStep}, nil
		}
		ref, ok := strings.CutPrefix(o.Source.Identifier, "docker-image://")
		if !ok {
			return nil, fmt.Errorf("sources like %s are not supported yet", o.Source.Identifier)
		}
		return c.add(d, "from", nil, &Step{Image: &Image{Ref: ref}}), nil
	case *pb.Op_Exec:
		parents, run, err := convertExec(o.Exec, inputs)
		if err != nil {
			return nil, err
		}
		return c.add(d, "run", parents, &Step{Run: run}), nil
	case *pb.Op_File:
		parents, actions, err := convertFile(o.File, inputs)
		if err != nil {
			return nil, err
		}
		return c.add(d, "copy", parents, &Step{Copy: &Copy{Actions: actions}}), nil
	case *pb.Op_Merge:
		var steps []*Step
		for _, i := range o.Merge.Inputs {
			steps = append(steps, inputs[i.Input]...)
		}
		return steps, nil
	}
	return nil, fmt.Errorf("operation %T is not supported yet", op.Op)
}

func (c *converter) add(d digest.Digest, kind string, parents []*Step, step *Step) []*Step {
	step.Parents = parents
	step.Command = c.describe(d)
	step.Name = c.name(d, kind)
	c.graph.Steps = append(c.graph.Steps, step)
	return step.Layers()
}

func convertExec(exec *pb.ExecOp, inputs [][]*Step) ([]*Step, *Run, error) {
	meta := exec.Meta
	run := &Run{Args: meta.Args, Env: meta.Env, Dir: meta.Cwd, User: meta.User}
	if exec.Security != pb.SecurityMode_SANDBOX {
		return nil, nil, fmt.Errorf("--security is not supported")
	}
	if slices.ContainsFunc(exec.Secretenv, func(s *pb.SecretEnv) bool { return !s.Optional }) {
		return nil, nil, fmt.Errorf("secrets are not supported, as results would depend on them")
	}
	var parents []*Step
	for _, mount := range exec.Mounts {
		switch {
		case mount.Dest == "/":
			if mount.Input >= 0 {
				parents = inputs[mount.Input]
			}
		case mount.MountType == pb.MountType_CACHE || mount.MountType == pb.MountType_TMPFS:
			// Bazel already keeps results. Commands can't rely on a cache.
			run.Temporary = append(run.Temporary, mount.Dest)
		case mount.MountType == pb.MountType_SECRET && mount.SecretOpt.GetOptional(),
			mount.MountType == pb.MountType_SSH && mount.SSHOpt.GetOptional():
			// The command also runs without it, unless it has required=true.
		default:
			return nil, nil, fmt.Errorf("--mount=type=%s is not supported yet", strings.ToLower(mount.MountType.String()))
		}
	}
	for _, p := range parents {
		if p == contextStep {
			return nil, nil, fmt.Errorf("commands can't run in the build context")
		}
	}
	return parents, run, nil
}

func convertFile(file *pb.FileOp, inputs [][]*Step) ([]*Step, []Action, error) {
	var parents []*Step
	var actions []Action
	for i, a := range file.Actions {
		// The actions of COPY, ADD and WORKDIR each continue with the last one.
		if i == 0 && a.Input >= 0 {
			parents = inputs[a.Input]
		} else if i > 0 && int(a.Input) != len(inputs)+i-1 {
			return nil, nil, fmt.Errorf("file operations that branch are not supported yet")
		}
		action, err := convertAction(a, inputs)
		if err != nil {
			return nil, nil, err
		}
		actions = append(actions, action)
	}
	return parents, actions, nil
}

func convertAction(a *pb.FileAction, inputs [][]*Step) (Action, error) {
	switch o := a.Action.(type) {
	case *pb.FileAction_Copy:
		if a.SecondaryInput < 0 || int(a.SecondaryInput) >= len(inputs) {
			return Action{}, fmt.Errorf("copies of files that the same step creates are not supported yet")
		}
		if len(o.Copy.IncludePatterns) > 0 {
			return Action{}, fmt.Errorf("include patterns are not supported yet")
		}
		source := inputs[a.SecondaryInput]
		if len(source) == 0 {
			return Action{}, fmt.Errorf("nothing to copy from")
		}
		from := source[len(source)-1]
		if from == contextStep {
			from = nil
		}
		mode := int(o.Copy.Mode)
		if mode < 0 {
			mode = 0
		}
		return Action{
			Kind:     "copy",
			Contents: o.Copy.DirCopyContents,
			Exclude:  o.Copy.ExcludePatterns,
			Mode:     mode,
			Owner:    owner(o.Copy.Owner),
			Path:     o.Copy.Dest,
			Source:   o.Copy.Src,
			Step:     from,
			Unpack:   o.Copy.AttemptUnpackDockerCompatibility,
			Wildcard: o.Copy.AllowWildcard,
		}, nil
	case *pb.FileAction_Mkdir:
		return Action{Kind: "mkdir", Path: o.Mkdir.Path, Mode: int(o.Mkdir.Mode), Owner: owner(o.Mkdir.Owner)}, nil
	case *pb.FileAction_Mkfile:
		return Action{Kind: "mkfile", Path: o.Mkfile.Path, Mode: int(o.Mkfile.Mode), Owner: owner(o.Mkfile.Owner), Data: o.Mkfile.Data}, nil
	case *pb.FileAction_Rm:
		return Action{Kind: "rm", Path: o.Rm.Path, Wildcard: o.Rm.AllowWildcard}, nil
	case *pb.FileAction_Symlink:
		return Action{Kind: "symlink", Path: o.Symlink.Newpath, Target: o.Symlink.Oldpath}, nil
	}
	return Action{}, fmt.Errorf("file action %T is not supported yet", a.Action)
}

// owner returns <user>:<group>, of which either can be a name or number.
func owner(o *pb.ChownOpt) string {
	part := func(u *pb.UserOpt) string {
		switch u := u.GetUser().(type) {
		case *pb.UserOpt_ByName:
			return u.ByName.Name
		case *pb.UserOpt_ByID:
			return fmt.Sprint(u.ByID)
		}
		return ""
	}
	if o == nil {
		return ""
	}
	return part(o.User) + ":" + part(o.Group)
}

func (c *converter) describe(d digest.Digest) string {
	m := c.metadata[d.String()]
	if name := m["llb.customname"]; name != "" {
		return name
	}
	if command := m["com.docker.dockerfile.v1.command"]; command != "" {
		return command
	}
	return d.String()
}

var (
	// position is what the names of steps start with if there are several stages.
	position = regexp.MustCompile(`^\[(?:(.*) )?(\d+)/\d+\] (\w+)`)
	special  = regexp.MustCompile(`[^a-zA-Z0-9]+`)
)

func (c *converter) name(d digest.Digest, kind string) string {
	name := kind
	if m := position.FindStringSubmatch(c.describe(d)); m != nil {
		stage := m[1]
		if stage == "" {
			stage = "image"
		}
		name = fmt.Sprintf("%s_%s_%s", stage, m[2], strings.ToLower(m[3]))
	}
	name = strings.Trim(special.ReplaceAllString(name, "_"), "_")
	unique := name
	for i := 2; c.names[unique]; i++ {
		unique = fmt.Sprintf("%s_%d", name, i)
	}
	c.names[unique] = true
	return unique
}
