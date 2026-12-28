# convert-dockerfile

Turns a Dockerfile into targets for Bazel that build the same image, step by step.
Projects that it uses CMake for become targets for each file, by means of
`convert-element-cmake`. After an edit of a source, only that file gets compiled,
and what uses it gets linked and put in the image again. `docker build` would run
all instructions from the first `COPY` that has the file.

## Usage

```bash
go run ./cmd/convert-dockerfile --workspace=example --name=greeter --update-lock example/app/Dockerfile
```

The directory of the Dockerfile is the build context, unless `--context` has another one.
That can't be the root of the workspace. The program writes `BUILD.bazel` in the context,
which therefore can be that of one Dockerfile only, and the others next to the Dockerfile:

| File | Has |
|---|---|
| `Dockerfile.lock.json` | The digests of base images, and URLs with digests of packages. Without `--update-lock` it isn't changed, and conversions don't use the network. |
| `Dockerfile.MODULE.bazel` | Repositories, for `include()` in `MODULE.bazel`. |
| `BUILD.bazel` | A target for each step, and one for the image: an archive for `docker load`. |

[`example/MODULE.bazel`](example/MODULE.bazel) is all that a workspace needs otherwise.
`--build-arg`, `--target` and `--tag` are like those of `docker build`.

To run an image without a container engine, as the tests do:

```bash
go run ./rules/image_tool run-image example/bazel-bin/app/greeter.tar
```

## How it works

BuildKit's own frontend translates the Dockerfile to LLB, its graph of operations,
so stages, arguments, `ONBUILD`, here-documents and so on have the meaning that
they have for Docker. That doesn't need a daemon. Each step then yields one layer:

| Instruction | Becomes |
|---|---|
| `FROM` | A download of the layers by digest (`image_base`). |
| `COPY`, `ADD`, `WORKDIR` | A layer that gets composed without running anything (`image_copy`). |
| `RUN` | Commands in a sandbox with the image as its root directory and without a network (`image_run`), unless a recognizer knows better. |

The steps that a project needs in order to be configured, such as installing its
compiler, are repositories instead of targets, because Bazel needs to know the
targets of the project before it builds anything.

**Recognizers** are Starlark files in
[`internal/recognize/builtin`](internal/recognize/builtin). They get the commands of a
`RUN` instruction, and tell which of these they know. Others can be added, or replaced,
with `--recognizers`.

- `apt.star`: `apt-get install` of packages. These get resolved when the lock file is
  updated, as of the time that `--snapshot` has, given what the image has already. This
  includes versions (`curl=8.5.0-2*`) and `apt-get upgrade`.
- `cmake.star`: `cmake`, `make` and `ninja`, over one or more `RUN` instructions.

Commands get separated if their effects on others are known: `cd`, `export`, `set -e`,
subshells, and `if` statements that only depend on arguments, such as `TARGETARCH`.

**Projects that use CMake** get configured as the Dockerfile says, in the image and with
its version of CMake. The commands that build and install then run with placeholders for
what the project would build, which shows where it ends up. Targets build the actual
files with the compiler of the image. Conversions use the sources without
their code, so that these don't repeat if only that changes.

If a project can't be converted, its commands run as they are. A message has the reason,
and so has `_image/BUILD.bazel` in the repository of the project.

All of this runs in user namespaces, with overlay mounts. Those need Linux 5.11 or later
and permission to create these: on Ubuntu 24.04, the sysctl
`kernel.apparmor_restrict_unprivileged_userns` needs to be 0.

## What doesn't work yet

Without an error, but as a whole:

- Projects that build shared libraries, use presets, build particular goals, or run what
  they have built in the same instructions.
- Projects that copy sources after or in between running commands that need these.

With an error:

- Commands that need the network, other than for the packages that `apt.star` recognizes.
  That excludes other repositories than those of the distribution. This is what stops
  most Dockerfiles of actual projects: they also use `npm`, `pip`, `apk`, `git clone`
  or `curl`.
- Two projects of which one uses the other.
- Mounts other than caches and `tmpfs`, secrets with `required=true`, and sources by URL.
  Commands run without other secrets, like they do if `docker build` doesn't get any.
- Build contexts of which a subdirectory has a `BUILD` file.
- Layers with zstd as their compression, and registries that need credentials.

Images aren't identical to those of Docker: modification times are fixed, and logs of
package managers are left out. Only Bazel has been tried, not Bonanza. Packages of Debian
haven't been tried either, only those of Ubuntu.

## Development

This is a Go module of its own, because BuildKit depends on a lot that the converters
don't. Its Go version determines which version of BuildKit it can use.

`rules/` is the Bazel module with the rules, and `rules/image_tool` the program that these
run. It only uses Go's standard library, so that it can be compiled without downloading
any modules. `DOCKERFILE_TOOLS` can be a directory with `image-tool`,
`convert-element-cmake` and `ninja`, for use instead of the ones that the rules compile
and download.

[`scripts/meta-dockerfile.sh`](../scripts/meta-dockerfile.sh) has the tests, including
one that builds the example, edits it, and checks which actions run.
