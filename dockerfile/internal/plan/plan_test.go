package plan

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/moby/buildkit/client/llb/sourceresolver"
	digest "github.com/opencontainers/go-digest"
	ocispecs "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/sstriker/buildstream-bazel/dockerfile/internal/graph"
	"github.com/sstriker/buildstream-bazel/dockerfile/internal/recognize"
)

type resolver struct{}

func (resolver) ResolveImageConfig(_ context.Context, ref string, _ sourceresolver.Opt) (string, digest.Digest, []byte, error) {
	return ref, digest.FromString(ref), []byte(`{"architecture":"amd64","os":"linux","config":{"Env":["PATH=/bin"]},"rootfs":{"type":"layers","diff_ids":["sha256:0"]}}`), nil
}

func newPlan(t *testing.T, dockerfile string) (*Plan, error) {
	t.Helper()
	g, err := graph.Load(context.Background(), []byte(dockerfile), graph.Options{
		Platform: ocispecs.Platform{OS: "linux", Architecture: "amd64"},
		Resolver: resolver{},
	})
	if err != nil {
		return nil, err
	}
	recognizers, err := recognize.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	return New(g, recognizers)
}

// describe returns the name and kind of each layer. A star marks repositories.
func describe(p *Plan) []string {
	var result []string
	for _, l := range p.Layers {
		star := ""
		if l.Repository {
			star = "*"
		}
		kind := map[Kind]string{Base: "base", Copy: "copy", Run: "run", Packages: "packages", CMake: "cmake"}[l.Kind]
		result = append(result, fmt.Sprintf("%s: %s%s", l.Name, kind, star))
	}
	return result
}

func TestPlan(t *testing.T) {
	for name, test := range map[string]struct {
		dockerfile []string
		want       []string
	}{
		"no project": {
			[]string{"FROM a", "RUN apt-get update && apt-get install -y b && touch /c", "COPY . /src"},
			[]string{"image_1_from: base", "image_2_run: packages", "image_2_run_part_2: run", "image_3_copy: copy"},
		},
		"project": {
			[]string{"FROM a", "RUN apt install -y cmake", "RUN touch /b", "COPY . /src", "WORKDIR /src", "RUN cmake -B b", "RUN cmake --build b", "RUN make -C b install"},
			[]string{"image_1_from: base*", "image_2_run: packages*", "image_3_run: run*", "image_4_copy: copy", "image_5_workdir: copy", "image_6_run: cmake"},
		},
		"commands after a project": {
			[]string{"FROM a", "COPY . /src", "RUN cmake -B b -S /src && make -C b && b/test", "RUN make -C b install"},
			[]string{"image_1_from: base*", "image_2_copy: copy", "image_3_run: cmake", "image_3_run_part_2: run", "image_4_run: run"},
		},
		"commands that need sources before a project": {
			[]string{"FROM a", "COPY . /src", "RUN /src/prepare", "RUN cmake -B b -S /src"},
			[]string{"image_1_from: base", "image_2_copy: copy", "image_3_run: run", "image_4_run: run"},
		},
		"optional secrets": {
			[]string{"FROM a", "RUN --mount=type=secret,id=a --mount=type=secret,id=b,env=B cat /run/secrets/a || true"},
			[]string{"stage_0_1_from: base", "stage_0_2_run: run"},
		},
		"environment from another stage": {
			[]string{"FROM a AS tools", "RUN touch /tool", "FROM b", "COPY --from=tools /tool /bin/", "COPY . /src", "RUN cmake -B b -S /src"},
			[]string{"stage_1_1_from: base*", "tools_1_from: base*", "tools_2_run: run*", "stage_1_2_copy: copy*", "stage_1_3_copy: copy", "stage_1_4_run: cmake"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := newPlan(t, strings.Join(test.dockerfile, "\n"))
			if err != nil {
				t.Fatal(err)
			}
			got := describe(p)
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("got  %q\nwant %q", got, test.want)
			}
		})
	}
}

func TestUnsupported(t *testing.T) {
	for _, instruction := range []string{
		"RUN --mount=type=secret,id=a,required=true cat /run/secrets/a",
		"RUN --mount=type=ssh,required=true true",
		"RUN --security=insecure true",
		"ADD https://github.com/a/b.git /b",
	} {
		if _, err := newPlan(t, "# syntax=docker/dockerfile:1-labs\nFROM a\n"+instruction); err == nil {
			t.Errorf("%s: no error", instruction)
		}
	}
}

func TestIgnored(t *testing.T) {
	got, err := Ignored("# comment\n/build\n*.md\ndocs/\n**/*.o\n\nall/**\n")
	want := []string{"build", "build/**", "*.md", "*.md/**", "docs", "docs/**", "**/*.o", "**/*.o/**", "all/**"}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := Ignored("[a-z]"); err == nil {
		t.Error("ranges are not supported, but this has no error")
	}
	got, err = Ignored("*\n!src/**\nsrc/*.o")
	if err != nil {
		t.Fatal(err)
	}
	expression := strings.Join(strings.Fields(globs(got)), " ")
	if want := `{f: None for f in glob([ "**", ], exclude = [ "*", "*/**", "src/*.o", "src/*.o/**", ]) + ` +
		`glob([ "src/**", ], exclude = [ "src/*.o", "src/*.o/**", ], allow_empty = True)}.keys()`; expression != want {
		t.Errorf("got  %s\nwant %s", expression, want)
	}
}
