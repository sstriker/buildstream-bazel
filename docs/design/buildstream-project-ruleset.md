# A ruleset for any BuildStream project

Status: partly implemented. The extension `bst` of
[`bonanza/freedesktop_sdk/project.bzl`](../../bonanza/freedesktop_sdk/project.bzl) loads a
project. None of this has run on a cluster yet, only with Bazel.

The goal is a ruleset for Bonanza that starts with a repository rule, which gets a
BuildStream project. After that, `build //...` converts and builds all of its elements.
Nobody runs a tool first, and nothing that a tool writes is checked in.

```starlark
bazel_dep(name = "rules_buildstream")

bst = use_extension("@rules_buildstream//:extensions.bzl", "bst")
bst.project(name = "sdk", url = "https://…", commit = "…")
use_repo(bst, "sdk")
```

A `BUILD` file with a macro of `@sdk` declares an alias for each element, which is what
has `//...` cover them. A project that has its own `MODULE.bazel` refers to its own
directory instead of a URL.

## What there is

In [`bonanza/`](../../bonanza/README.md), elements are repositories that get evaluated once
something needs them, which obtain sources, convert, and fall back to the commands of the
element. The name of the module is still that of freedesktop-sdk. What a person still runs is:

| What | Why it isn't part of the build |
| --- | --- |
| `update_toolchains.py`, which writes `toolchains.bzl` | It seemed that Bazel has to know compilers up front |
| `update_needed.py`, which writes `needed.json` | It is about earlier builds. Without it, those only take longer |

`resolve.py` runs as part of the build, unless `bst.project()` has its output already.
freedesktop-sdk still has that, so that a new cluster doesn't start with loading it.

## Loading the project

A repository rule runs the loader and has `elements.json` as its output. The extension that
declares repositories reads that. It only depends on files of the project that BuildStream
loads, not on the ones that elements have as a source.

Two loaders are possible:

1. **BuildStream itself**, like `resolve.py` does now. Includes, options, variables and
   junctions then have their actual meaning. Projects can have plugins, which are written in
   Python: freedesktop-sdk has its own, and gets others by way of junctions.
2. **A loader in Go.** `cmd/write-a` has part of one: it composes YAML files, and knows
   variables and a number of conditions. It rejects dependencies by way of a junction, and
   can't run plugins, so each kind needs an implementation of ours.

The first is what there is. It works for all projects, and tells what the second has to
yield: `elements.json` of freedesktop-sdk has 991 elements to compare with. The second is
worth it once it equals that. A project with plugins that it doesn't know can keep using
the first.

`buildstream.json` lists what gets downloaded: BuildStream, what it needs, and the plugins
that other projects get with `pip`. Loading freedesktop-sdk takes 11 seconds, and has the
same output as before. As it gets its plugins by way of junctions, BuildStream downloads
these itself, so the command uses the network. The commits and checksums of junctions are
part of the project, so what it obtains is fixed.

Not every project needs the files of its junctions afterwards. If an element of a junction
has a local source, the loader copies that, unless the junction is a part of the project.

## Sources

BuildStream has plugins for sources. Each does two things: it downloads something, and puts
that in the directory where an element gets built. The first part has equivalents, in
[`sources.bzl`](../../bonanza/freedesktop_sdk/sources.bzl):

| Kinds | Obtained with |
| --- | --- |
| `tar`, `zip`, `remote`, `pypi`, `cpan`, `cargo2`, `go_mod_vendor` and others that have a checksum | `repository_ctx.download()` |
| `git_repo`, `git_module` | A repository for each commit, that runs `git` |
| `docker` | A repository for each image, that runs `fetch-container-image` |
| `local`, `patch`, `patch_queue` | A symlink to the file or directory of the project |

- For a file with a checksum, no command runs on a worker. Bonanza has a fetcher for that, and
  its result only depends on the URLs and the checksum. The elements of freedesktop-sdk
  refer to 4812 of such files, of which 2721 are different. Adding a source to an element
  only downloads that one.
- Bonanza has no equivalent for Git: Bazel's `git_repository()` runs `git`, and deletes the
  repository afterwards. Projects may derive their version from tags, so that is needed
  here. `git_commit()` keeps it. Elements that use the same commit share it.
- Registries want a token for images. A change to Bonanza's fetcher that obtains these is
  under way, which makes the program unnecessary.

The second part is specific to BuildStream. It is in Go, in `internal/bstbuild/source`. A
project that has plugins of its own can add a program `stage-<kind>`, like those that exist
for `cargo2` and `go_mod_vendor`.

## Compilers

A compiler gets discovered once something uses it, like everything else. That needs some
care, as Bazel and Bonanza read all registered `toolchain()` targets before they choose one.
But these are just declarations: a name, constraints, and the label of the actual compiler.
Nothing evaluates that label, until a target chooses the toolchain. So what has to be known
up front is which names there can be, not what they stand for.

**The names are those of elements.** The project gives these, without building anything. There
is a declaration for each element that builds something, and one platform with its
constraint. Most of them never get used.

**The repository of an element finds its compiler.** Before it converts anything:

1. `recognize-toolchain` inspects the sandbox, and tells which elements the compiler consists
   of. As for conversions, the sandbox has interfaces, and only what the compiler consists
   of has to be built.
2. Of all elements that have these in their sandbox, take the one with the fewest others, and
   the first in the order of the build if there are several. Layouts tell, so this doesn't
   evaluate anything else. That element gives the name.
3. `BUILD` files get the constraint with that name.

So elements with the same compiler use the same name, and share what they compile. The
repository behind a name inspects the sandbox of that element in turn, and assembles the
compiler. It fails if that consists of something else.

For freedesktop-sdk, this gives the same as `toolchains.bzl`. For each of its compilers, the
element with the name has that same compiler:

| Compiler | Used by | Name |
| --- | --- | --- |
| Seed | 29 | `bootstrap/gnu-config` |
| `gcc-stage1`, before there is a C library | 1 | `bootstrap/glibc` |
| `gcc-stage1` | 1 | `bootstrap/libxcrypt` |
| `gcc-stage2` | 27 | `bootstrap/zstd` |
| `gcc-stage2`, with the actual `libgcc_s` | 1 | `bootstrap/binutils` |
| `bootstrap/gcc` | 13 | `components/m4` |
| `components/gcc` | 576 | `components/sign-file` |
| Seed for i686 | 25 | `bootstrap/gnu-config` of the junction |
| `gcc-stage1` for i686 | 1 | `bootstrap/glibc` of the junction |

The seeds have the same files, which `toolchains.bzl` knows, so uses one. Here, the second
has a name of its own, and what uses it compiles again. If that matters, the repository behind
a name can compare the files with those of names that precede it, and be an alias.

To find out:

- What 789 declarations and platforms cost. Elements have 509 different sandboxes, so there
  could be fewer.
- What it costs to inspect the sandbox of each element. `toolchains.bzl` only needs 15.

## What is specific to a project

`bst.project()` and `bst.element()` in
[`MODULE.bazel`](../../bonanza/freedesktop_sdk/MODULE.bazel) have all of it:

- The flags of compilers aren't there, as these are in the environment of elements. Those
  that most elements have are what toolchains use.
- The Rust compiler is the name of an element, and those of what it needs. A recognizer,
  like GCC and Clang have, would make that unnecessary.
- The number of jobs, and changes of commands, are optional.
- `needed.json` is optional as well.

## Go instead of Python

The other tools of this repository are in Go. `bonanza/` had 7500 lines of Python, without unit
tests. Whole builds are in Go now, as `build-element` and `build-image`. Port the rest as
well:

- Conversions no longer need the Python of `ubuntu_rootfs`, so that a new version of that
  doesn't repeat all of them.
- What the scripts have in common with Go programs, such as reading what `build-tracer`
  writes, exists once.
- `go test` and the linters cover it.

What stays in Python:

- `resolve.py`, for as long as BuildStream loads the project.
- `backend.py` of `convert-element-pyproject`, as it calls the build backend of a project,
  inside of the Python that the project uses.

**Many small programs, instead of one.** Each program is an input of everything that it
builds. In one program, an edit of any part would repeat all builds. Now, each repository
only has the modules that it uses. The equivalent is a program for each of these, that
imports as little as possible. `integration-replay` is an example. The binary only changes
if a package that it imports does.

**The order matters**, as replacing a script repeats what it has built:

| Step | Lines of Python | Repeats |
| --- | --- | --- |
| 1. Conversions: `introspect`, `dry_run`, `configure`, `narrow`, `integration`, `convert_element` and others | 4400 | Conversions, but only targets whose `BUILD` files change |
| 2. The scripts that people run, and those of the root file system | 600 | Nothing |

Until then, `build_element.py`, `partial_build.py`, `namespaces.py`, `record.py`, `images.py` and
`interfaces.py` have parts of `internal/bstbuild` as well, as conversions use these. A
change of one has to be made in both.

Each program has to yield the same as the script that it replaces. For conversions, that is
the output for real elements of freedesktop-sdk.

## Steps

1. Find compilers upon use, instead of in `toolchains.bzl`.
2. Try all of this on a cluster, with a small set of elements. After that, have
   freedesktop-sdk load without its `elements.json`.
3. Port conversions to Go.
4. Give the rules a module of their own, `rules_buildstream`, apart from the settings of
   freedesktop-sdk.
5. Consider the loader in Go.

A project of eight elements builds with Bazel, without anything but `bst.project()`. It has a
junction, a patch, a library with a filter, a program that uses it and an image. Neither the
library nor the program gets built whole.
