# Building freedesktop-sdk with Bonanza

This builds [freedesktop-sdk](https://gitlab.com/freedesktop-sdk/freedesktop-sdk)
the way that BuildStream does, with every element being a repository that
Bonanza evaluates on a worker:

    bonanza_bazel build @freedesktop_sdk//bootstrap/build/gcc-stage1

`components/zlib.bst` becomes `@freedesktop_sdk//components/zlib`. Elements of
a junction, like `cross-compilers/freedesktop-sdk-i686.bst:bootstrap/gcc.bst`,
become `@freedesktop_sdk//cross-compilers/freedesktop-sdk-i686.bst/bootstrap/gcc`.

This is not a conversion: elements run their own commands in a sandbox.
[`..`](../README.md#elements-of-freedesktop-sdk) converts them to BUILD
files, using the `elements.json` of this directory.

## How it works

1. `resolve.py` uses BuildStream to load the project, and writes what it needs
   to know about each element to `elements.json`: commands with all variables
   expanded, sources, and the layout of the sandbox. BuildStream is not needed
   after this. In the sandbox of a build, `compositions.py` replaces `compose`
   elements that only merge others by a `filter` element for each of these.
2. `sources.bzl` declares a repository that has the sources of an element, for
   each element that has any. Bonanza downloads files with a checksum itself.
   There is a repository for each Git commit and container image. The mirrors
   of freedesktop-sdk are tried first, then upstream. It is the other way
   around for crates and Go modules, as GitLab limits the number of requests.
3. It also declares a repository for each element, whose rule `built_element()`
   runs [`build-element`](../../internal/bstbuild). That does what BuildStream would do to build the
   element: stage dependencies, run integration commands, stage sources, run
   commands, and collect the result. The commands of elements that build
   something get recorded, as `record.go` describes. `@freedesktop_sdk` only
   refers to these repositories.
4. Elements use each other through the repositories of `artifact()`. These have a
   symlink to the files that an element installs, so that elements don't depend
   on recordings.

Elements are not targets, because the rules that convert them need the recording
to know what targets there are. Like Bazel, Bonanza evaluates repositories
without using the outputs of actions.

Programs are static, and the Python scripts run on the Python of
[`../rootfs`](../rootfs), so workers need to provide nothing but a shell. The first element is an image that
freedesktop-sdk publishes, and all others get built with the elements before
them.

Workers that permit unprivileged user namespaces are a lot faster, as `proot`
has to be used elsewhere. On a machine with 4 cores, GNU gettext takes 239
seconds instead of 518. As a single process of `proot` handles the system calls
of the entire build, having more cores makes the difference larger. Ubuntu needs
the sysctl `kernel.apparmor_restrict_unprivileged_userns` to be 0.

## Limits of the workers

Commands of this project write more than those of most others. The
`bonanza_worker` of the demo deployment allows for 1 GB and 100 000 files.
`bootstrap/build/gcc-stage1.bst` writes 6.6 GB, in 170 000 files.

## Parallelism

If workers provide a jobserver (Bonanza's `jobserver_slots` option), the
commands of elements use it. An element can then use all processors of a worker,
without overloading the worker if there are others. It needs elements to have
make 4.4 and Ninja 1.13 or later, which is not the case for ones that use the
binary seed. Those and elements on workers without a jobserver run the number of
jobs in `elements.json`, which `bst.element()` in `MODULE.bazel` can set.

## Updating

Change the URL in `bst.project()` of `MODULE.bazel`, and remove its `elements`. Compare
`targets` to what `make build` of freedesktop-sdk builds. The build then loads the project
itself. To save what it finds, build `@bst_elements//:elements.json`, and copy the result to
`elements.json`.

## Other projects

A module of your own can declare another project, which replaces freedesktop-sdk:

```starlark
bst = use_extension("@bonanza_freedesktop_sdk//:project.bzl", "bst")
bst.project(directory = "//:project.conf")
```

`project.bzl` describes the other settings, which are all optional. To have targets use the
compilers of the project, register these too:

```starlark
elements = use_extension("@bonanza_rules//:extensions.bzl", "elements")
use_repo(elements, "converted_sdk", "sdk_toolchains")
register_toolchains("@sdk_toolchains//:all")
register_execution_platforms("//:worker", "//compilers:all")
```

`//:worker` is the platform of your workers, and `compilers/BUILD.bazel` has a macro:

```starlark
load("@bonanza_freedesktop_sdk//:platforms.bzl", "compiler_platforms")

compiler_platforms(parent = "//:worker")
```

## Differences with BuildStream

- Bonanza alters symlinks and does not store empty directories. Artifacts list
  these in `tree.json`.
- Commands that change the owner of files do nothing. Workers do not permit it,
  and artifacts do not record it in either case.
- Commands have access to the network, if the worker has. BuildStream only
  permits this for elements that ask for it.
