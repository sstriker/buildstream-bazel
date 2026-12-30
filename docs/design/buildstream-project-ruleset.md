# A ruleset for any BuildStream project

Status: proposal.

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

Everything after the first step exists, in [`bonanza/`](../../bonanza/README.md): elements
are repositories that get evaluated once something needs them, which obtain sources,
convert, and fall back to the commands of the element. What a person runs now, or has
written down, is:

| What | Why it isn't part of the build |
| --- | --- |
| `resolve.py`, which writes `elements.json` | It needs BuildStream |
| `update_toolchains.py`, which writes `toolchains.bzl` | It seemed that Bazel has to know compilers up front |
| `update_needed.py`, which writes `needed.json` | It is about earlier builds |
| Names, flags and changes of commands in `stages.bzl` and `resolve.py` | They are specific to freedesktop-sdk |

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

Start with the first. It works for all projects, and tells what the second has to yield:
`elements.json` of freedesktop-sdk has 991 elements to compare with. The second is worth it
once it equals that. A project with plugins that it doesn't know can keep using the first.

To find out: whether BuildStream can load a project on a worker, where it starts
`buildbox-casd`, and whether plugins from junctions can be repositories, as commands of
repository rules shouldn't use the network.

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

## What is specific to freedesktop-sdk

- The flags in `SDK_COPTS` are in the environment of each element, so `elements.json` can
  tell.
- The Rust compiler needs a recognizer, like GCC and Clang have.
- `PARALLEL_JOBS` and `COMMAND_CHANGES` become attributes of `bst.project()`, or a file that
  it refers to.
- `needed.json` remains optional, as a file as well. Without it, the first build of each
  element has to find out, which is slower but gives the same result.

## Go instead of Python

`bonanza/` has 7500 lines of Python, without unit tests. The other tools of this repository
are in Go. Port these as well:

- Whole builds and conversions no longer need the Python of `ubuntu_rootfs`, so that a new
  version of that doesn't repeat all of them.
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

**The order matters**, as replacing a script repeats what it has built. All whole builds are
due to be repeated anyway in the next full run, because of how plans for
[integration commands](artifacts-from-targets.md) work. So port what these use before that:

| Step | Lines of Python | Repeats |
| --- | --- | --- |
| 1. Whole builds: `build_element`, `namespaces`, `record`, `images`, `interfaces`, `partial_build`, `find_needed`, and the sources of Cargo and Go | 1700 | All whole builds, which is due anyway |
| 2. Obtaining sources: `fetch` | 130 | Downloads, unless the output is the same |
| 3. Conversions: `introspect`, `dry_run`, `configure`, `narrow`, `integration`, `convert_element` and others | 4400 | Conversions, but only targets whose `BUILD` files change |
| 4. The scripts that people run, and those of the root file system | 600 | Nothing |

Scripts that conversions share with whole builds have to exist twice between steps 1 and 3.

Each program has to yield the same as the script that it replaces. For conversions, that is
the output for real elements of freedesktop-sdk. For whole builds, it is the artifact of
test elements that cover each kind of source and element, and of some real ones that don't
take long.

## Steps

1. Port whole builds to Go.
2. Move what is specific to freedesktop-sdk to `elements.json` or a settings file. Names in
   the rules, such as `sdk_toolchains`, come from `bst.project()`.
3. Run `resolve.py` as a repository rule.
4. Try it with a small project other than freedesktop-sdk, with and without junctions.
5. Find compilers upon use, instead of in `toolchains.bzl`.
6. Port conversions to Go.
7. Consider the loader in Go.
